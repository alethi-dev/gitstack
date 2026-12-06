// Package manifest reads and writes .gitstack/branch-reviews.json — the
// client-side sidecar that maps a branch's tip and per-review tip SHAs.
// It also owns the sibling sidecar files in .gitstack/ (pending-force,
// pending-resolves, last-branch) that the verbs use to communicate state
// from one invocation to the next.
package manifest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/stackref"
)

// Dir is the working-tree directory holding the manifest and sidecars.
const Dir = ".gitstack"

// File is the manifest's filename inside Dir.
const File = "branch-reviews.json"

// Sidecar filenames.
const (
	PendingForceFile    = "pending-force.json"
	PendingResolvesFile = "pending-resolves.json"
	LastBranchFile      = "last-branch"
	PushRejectedFile    = "push-rejected.json"
	// PushRejectedHistoryDir holds the last few rejected-push transcripts,
	// one file per attempt named by its timestamp, so a retry never
	// overwrites the attempt that explained the failure (issue #268).
	PushRejectedHistoryDir = "push-rejected"
	// PushRejectedHistoryKeep is how many past transcripts are kept.
	PushRejectedHistoryKeep = 5
)

// Manifest is the canonical on-disk representation. The wire format is
// identical to the file format because the manifest is hashed into a git
// blob and pushed verbatim.
type Manifest struct {
	Branch    string        `json:"branch"`
	BranchTip string        `json:"branch_tip"`
	Reviews   []ManifestRow `json:"reviews"`
	Resolves  []string      `json:"resolves,omitempty"`
	// Fixes lists the issues this stack fixes, as references typed with
	// --fixes ("I12", "#12", "ENG-12"). The link is branch-scoped, not
	// per-review: the server closes each issue only once every review on
	// the branch is landed or abandoned (the same condition `gs cleanup
	// --dry-run` verifies), never when an individual review lands. The
	// server resolves each reference when a push adds it and keeps the
	// link itself; the manifest keeps the text only as input.
	Fixes Refs `json:"fixes,omitempty"`
	// Base is the branch the stack lands into when it is not the repo's
	// default branch (e.g. "release/1.x"); empty means the default. Like
	// Fixes it is branch-scoped. An absent base never retargets a stack: the
	// server falls back to the base its reviews already carry, so a client
	// that drops the field when it rewrites the manifest cannot move the
	// stack onto the default branch by accident.
	Base string `json:"base,omitempty"`
}

// ManifestRow is one entry in the bottom-up ordered review list.
type ManifestRow struct {
	ReviewID string `json:"review_id"`
	TipSHA   string `json:"tip_sha"`
}

var sha40Re = regexp.MustCompile(`^[0-9a-f]{40}$`)

// ValidBranchName reports whether name is a branch name the manifest
// accepts (for Branch and Base): stackref's rule, shared with the server.
func ValidBranchName(name string) bool {
	return stackref.ValidBranchName(name) == nil
}

// ErrNotFound signals the manifest file is absent.
var ErrNotFound = errors.New("manifest: not found")

// BranchMismatchError signals the loaded manifest belongs to a different
// branch than the caller is currently on. Callers that hold a known
// branch name should use LoadForBranch and surface this error to the user
// rather than treating the foreign manifest as their own.
type BranchMismatchError struct {
	Manifest string // branch name stored in the manifest
	Current  string // branch name HEAD is on
	Path     string // absolute path to the manifest file
}

func (e *BranchMismatchError) Error() string {
	return fmt.Sprintf("manifest belongs to branch %q but HEAD is on %q (file: %s)",
		e.Manifest, e.Current, e.Path)
}

// Validate checks the manifest's *shape*. The git-graph ancestry check (each
// review tip an ancestor of the next; last tip equals branch_tip) lives in
// the server-side pre-receive hook since it needs `git merge-base
// --is-ancestor` against the bare repo.
func (m *Manifest) Validate() error {
	if m == nil {
		return errors.New("manifest: nil")
	}
	if !ValidBranchName(m.Branch) {
		return fmt.Errorf("manifest: invalid branch %q", m.Branch)
	}
	if m.BranchTip != "" && !sha40Re.MatchString(m.BranchTip) {
		return fmt.Errorf("manifest: invalid branch_tip %q", m.BranchTip)
	}
	seen := make(map[string]struct{}, len(m.Reviews))
	for i, r := range m.Reviews {
		if !reviewid.Valid(r.ReviewID) {
			return fmt.Errorf("manifest: review[%d] invalid review_id %q", i, r.ReviewID)
		}
		if _, dup := seen[r.ReviewID]; dup {
			return fmt.Errorf("manifest: review[%d] duplicate review_id %q", i, r.ReviewID)
		}
		seen[r.ReviewID] = struct{}{}
		if !sha40Re.MatchString(r.TipSHA) {
			return fmt.Errorf("manifest: review[%d] invalid tip_sha %q", i, r.TipSHA)
		}
	}
	if len(m.Reviews) > 0 && m.BranchTip != "" {
		last := m.Reviews[len(m.Reviews)-1].TipSHA
		if last != m.BranchTip {
			return fmt.Errorf("manifest: last review tip %s != branch_tip %s", last, m.BranchTip)
		}
	}
	if m.Base != "" {
		if !ValidBranchName(m.Base) {
			return fmt.Errorf("manifest: invalid base %q", m.Base)
		}
		if m.Base == m.Branch {
			return fmt.Errorf("manifest: base %q is the stack's own branch", m.Base)
		}
	}
	seenFix := make(map[string]struct{}, len(m.Fixes))
	for i, ref := range m.Fixes {
		if !ValidRef(ref) {
			return fmt.Errorf("manifest: fixes[%d] invalid issue reference %q", i, ref)
		}
		if _, dup := seenFix[ref]; dup {
			return fmt.Errorf("manifest: fixes[%d] duplicate issue reference %q", i, ref)
		}
		seenFix[ref] = struct{}{}
	}
	return nil
}

// Refs are issue references as --fixes typed them: a prefix and a key
// ("I12", "#12", "ENG-12"). A gs before references wrote issue numbers,
// which read as GitHub's "#<n>".
type Refs []string

// UnmarshalJSON reads a list of references, a number among them as
// "#<n>".
func (r *Refs) UnmarshalJSON(b []byte) error {
	var raw []json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	out := make(Refs, 0, len(raw))
	for _, item := range raw {
		var s string
		if err := json.Unmarshal(item, &s); err == nil {
			out = append(out, s)
			continue
		}
		var n int64
		if err := json.Unmarshal(item, &n); err != nil {
			return fmt.Errorf("fixes: %s is neither a reference nor an issue number", item)
		}
		out = append(out, "#"+strconv.FormatInt(n, 10))
	}
	*r = out
	return nil
}

// maxRefLen bounds one reference.
const maxRefLen = 100

// ValidRef reports whether ref is shaped like a reference: one word of
// printable characters, at most 100 bytes. Which tracker it names, and
// whether its key is well formed, is the server's to say.
func ValidRef(ref string) bool {
	if ref == "" || len(ref) > maxRefLen {
		return false
	}
	for _, c := range ref {
		if c <= ' ' || c == 0x7f {
			return false
		}
	}
	return true
}

// NormalizeRef is ref as the manifest keeps it: surrounding space dropped,
// and a bare number, which --fixes always took for a GitHub issue, as
// "#<n>".
func NormalizeRef(ref string) string {
	ref = strings.TrimSpace(ref)
	if ref != "" && strings.Trim(ref, "0123456789") == "" {
		return "#" + ref
	}
	return ref
}

// AddFixes merges references into m.Fixes, preserving declaration order
// and dropping duplicates and blanks. Idempotent per reference.
func (m *Manifest) AddFixes(refs []string) {
	seen := make(map[string]struct{}, len(m.Fixes))
	for _, ref := range m.Fixes {
		seen[ref] = struct{}{}
	}
	for _, ref := range refs {
		ref = NormalizeRef(ref)
		if ref == "" {
			continue
		}
		if _, dup := seen[ref]; dup {
			continue
		}
		seen[ref] = struct{}{}
		m.Fixes = append(m.Fixes, ref)
	}
}

// LoadForBranch is Load with a branch-name guard. Returns
// *BranchMismatchError when the manifest exists but was written for a
// different branch — that's almost always a sign the caller switched
// branches without clearing the workdir-scoped manifest. Use this when
// you know the current branch and want to refuse acting on stale state.
func LoadForBranch(workdir, branch string) (*Manifest, error) {
	workdir, err := gitcmd.StateRoot(workdir)
	if err != nil {
		return nil, err
	}
	m, err := loadAt(workdir)
	if err != nil {
		return nil, err
	}
	if branch != "" && m.Branch != "" && m.Branch != branch {
		return nil, &BranchMismatchError{
			Manifest: m.Branch,
			Current:  branch,
			Path:     filepath.Join(workdir, Dir, File),
		}
	}
	return m, nil
}

// Load reads the manifest from workdir/.gitstack/branch-reviews.json. Returns
// ErrNotFound when the file is absent.
func Load(workdir string) (*Manifest, error) {
	root, err := gitcmd.StateRoot(workdir)
	if err != nil {
		return nil, err
	}
	return loadAt(root)
}

// loadAt is Load for a root StateRoot already resolved.
func loadAt(root string) (*Manifest, error) {
	body, err := readState(root, File)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("manifest: read: %w", err)
	}
	return UnmarshalValid(body)
}

// Save writes m to workdir/.gitstack/branch-reviews.json, creating the
// directory if absent and ensuring the bookkeeping in it is ignored via the
// repo's machine-local info/exclude (see EnsureStateExcluded). The write is atomic via tempfile + rename.
func Save(workdir string, m *Manifest) error {
	workdir, err := gitcmd.StateRoot(workdir)
	if err != nil {
		return err
	}
	body, err := MarshalBlob(m)
	if err != nil {
		return err
	}
	if err := EnsureStateExcluded(workdir); err != nil {
		return err
	}
	return writeState(workdir, File, body)
}

// MarshalBlob returns the canonical bytes pushed as the manifest blob (D12).
// Save writes these same bytes, so the local file and the pushed blob hash to
// the same SHA when their contents match.
func MarshalBlob(m *Manifest) ([]byte, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	body, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(body, '\n'), nil
}

// MarshalPersistent marshals m's persistent content only: push-transient
// fields (resolves — drained thread ids the server's hook consumes on push)
// are zeroed on a copy first. This is the canonical form for the on-disk
// manifest file and the local mirror ref, which must stay byte-comparable;
// the transient-bearing MarshalBlob form exists only on the wire to the
// server. m is not mutated.
func MarshalPersistent(m *Manifest) ([]byte, error) {
	c := *m
	c.Resolves = nil
	return MarshalBlob(&c)
}

// UnmarshalBlob parses the canonical manifest-blob bytes produced by
// MarshalBlob back into a *Manifest. It is the exact inverse of MarshalBlob:
// the bytes round-trip without loss. Unknown fields are rejected so a blob
// written by a newer schema surfaces as an error rather than silently
// dropping data. Load parses the on-disk file with it too.
func UnmarshalBlob(b []byte) (*Manifest, error) {
	var m Manifest
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("manifest: parse: %w", err)
	}
	return &m, nil
}

// UnmarshalValid is UnmarshalBlob plus Validate: the parse for a manifest
// gs did not just build itself (the on-disk file, the blob a server serves
// at the manifest ref, a server's JSON). gs hands its review tips and
// branch names to git, so a manifest whose tips are not commit ids is
// refused here rather than reaching a git command line.
func UnmarshalValid(b []byte) (*Manifest, error) {
	m, err := UnmarshalBlob(b)
	if err != nil {
		return nil, err
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return m, nil
}

// Clear removes the manifest file. Sidecars are left in place.
func Clear(workdir string) error {
	return clearSidecar(workdir, File)
}

// PendingForce is the sidecar that records "next push needs --force-with-lease
// for this branch". gs commit / gs amend write it on a non-FF rewrite; gs push
// reads and clears it.
type PendingForce struct {
	Branches []string `json:"branches"`
}

// LoadPendingForce reads the sidecar, returning (nil, nil) if absent.
func LoadPendingForce(workdir string) (*PendingForce, error) {
	return loadJSON[PendingForce](workdir, PendingForceFile)
}

// SavePendingForce writes the sidecar atomically.
func SavePendingForce(workdir string, p *PendingForce) error {
	return saveJSON(workdir, PendingForceFile, p)
}

// ClearPendingForce removes the sidecar; absent is not an error.
func ClearPendingForce(workdir string) error {
	return clearSidecar(workdir, PendingForceFile)
}

// AddPendingForce marks the named branch as requiring --force-with-lease on
// the next push. Idempotent.
func AddPendingForce(workdir, branch string) error {
	p, err := LoadPendingForce(workdir)
	if err != nil {
		return err
	}
	if p == nil {
		p = &PendingForce{}
	}
	for _, b := range p.Branches {
		if b == branch {
			return nil
		}
	}
	p.Branches = append(p.Branches, branch)
	return SavePendingForce(workdir, p)
}

// RemovePendingForce clears the named branch from pending-force. If it was the
// last branch, the sidecar is removed.
func RemovePendingForce(workdir, branch string) error {
	if branch == "" {
		return nil
	}
	p, err := LoadPendingForce(workdir)
	if err != nil {
		return err
	}
	if p == nil {
		return nil
	}
	next := p.Branches[:0]
	removed := false
	for _, b := range p.Branches {
		if b == branch {
			removed = true
			continue
		}
		next = append(next, b)
	}
	if !removed {
		return nil
	}
	if len(next) == 0 {
		return ClearPendingForce(workdir)
	}
	p.Branches = next
	return SavePendingForce(workdir, p)
}

// PendingResolves is the sidecar accumulating --resolves comment ids between
// commits. gs push reads and clears it, merging the list into the manifest
// blob's optional fields.
type PendingResolves struct {
	Resolves []string `json:"resolves,omitempty"`
}

// LoadPendingResolves reads the sidecar, returning (nil, nil) if absent.
func LoadPendingResolves(workdir string) (*PendingResolves, error) {
	return loadJSON[PendingResolves](workdir, PendingResolvesFile)
}

// SavePendingResolves writes the sidecar atomically.
func SavePendingResolves(workdir string, p *PendingResolves) error {
	return saveJSON(workdir, PendingResolvesFile, p)
}

// ClearPendingResolves removes the sidecar; absent is not an error.
func ClearPendingResolves(workdir string) error {
	return clearSidecar(workdir, PendingResolvesFile)
}

// AppendPendingResolves merges resolves into the sidecar, creating it if
// absent. Idempotent on each id.
func AppendPendingResolves(workdir string, resolves []string) error {
	p, err := LoadPendingResolves(workdir)
	if err != nil {
		return err
	}
	if p == nil {
		p = &PendingResolves{}
	}
	p.Resolves = mergeUnique(p.Resolves, resolves)
	return SavePendingResolves(workdir, p)
}

// PushRejected is the sidecar written by gs push when git push fails with a
// categorizable failure (non-fast-forward, stale info, etc.). Its presence
// alone marks the repo as needing reconciliation; the body is informational.
type PushRejected struct {
	Reason string `json:"reason"`
	// Code is the diagnosis's code ("blocked" for a push the repo's
	// maintainers refuse because they blocked the pusher); "" for older
	// sidecars and unclassified refusals.
	Code   string `json:"code,omitempty"`
	Stderr string `json:"stderr,omitempty"`
	// At is when the push was rejected (RFC 3339, UTC). Older sidecars
	// predate the field and read back empty.
	At string `json:"at,omitempty"`
}

// LoadPushRejected reads the sidecar, returning (nil, nil) if absent.
func LoadPushRejected(workdir string) (*PushRejected, error) {
	return loadJSON[PushRejected](workdir, PushRejectedFile)
}

// SavePushRejected writes the sidecar atomically and files a copy under
// PushRejectedHistoryDir, keeping the newest PushRejectedHistoryKeep. The
// latch file is what the next gs sync consumes; the history is for the
// person reading what actually happened, which the latch alone lost when a
// retry overwrote it (issue #268). A failure to file the copy never fails
// the save.
func SavePushRejected(workdir string, pr *PushRejected) error {
	if err := saveJSON(workdir, PushRejectedFile, pr); err != nil {
		return err
	}
	root, err := gitcmd.StateRoot(workdir)
	if err != nil {
		return nil
	}
	// The history folder must be a real directory, like Dir itself: a
	// symlinked one is skipped, never written into or pruned.
	dir := filepath.Join(root, Dir, PushRejectedHistoryDir)
	rel := Dir + "/" + PushRejectedHistoryDir
	if err := realDir(dir, rel); errors.Is(err, os.ErrNotExist) {
		if os.Mkdir(dir, 0o700) != nil || realDir(dir, rel) != nil {
			return nil
		}
	} else if err != nil {
		return nil
	}
	body, err := json.MarshalIndent(pr, "", "  ")
	if err != nil {
		return nil
	}
	at, err := time.Parse(time.RFC3339, pr.At)
	if err != nil {
		at = time.Now()
	}
	stamp := at.UTC().Format(transcriptStamp)
	name := stamp + ".json"
	// Two rejections within the same second keep both; the suffix sorts
	// after the bare name so the later attempt stays the newest.
	for i := 1; ; i++ {
		if _, statErr := os.Lstat(filepath.Join(dir, name)); statErr != nil {
			break
		}
		name = stamp + fmt.Sprintf("~%d.json", i)
	}
	_ = atomicWrite(filepath.Join(dir, name), append(body, '\n'), 0o600)
	prunePushRejectedHistory(root, dir)
	return nil
}

// transcriptStamp is the time layout of a transcript's name in the
// history folder: RFC 3339 in UTC, with dashes for the colons.
const transcriptStamp = "2006-01-02T15-04-05Z"

// transcriptName matches the names SavePushRejected gives transcripts.
var transcriptName = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}-\d{2}-\d{2}Z(~\d+)?\.json$`)

// prunePushRejectedHistory keeps the newest PushRejectedHistoryKeep
// transcripts in dir (names sort by timestamp) and removes the rest. Only
// files named like a transcript that the repo does not commit count;
// anything else in the folder is left alone.
func prunePushRejectedHistory(root, dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var names []string
	for _, e := range entries {
		if !e.Type().IsRegular() || !transcriptName.MatchString(e.Name()) {
			continue
		}
		tracked, err := trackedAs(root, Dir+"/"+PushRejectedHistoryDir+"/"+e.Name())
		if err != nil {
			return
		}
		if tracked == "" {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for len(names) > PushRejectedHistoryKeep {
		_ = os.Remove(filepath.Join(dir, names[0]))
		names = names[1:]
	}
}

// ClearPushRejected removes the sidecar; absent is not an error.
func ClearPushRejected(workdir string) error {
	return clearSidecar(workdir, PushRejectedFile)
}

// LoadLastBranch reads .gitstack/last-branch; returns ("", nil) if absent.
func LoadLastBranch(workdir string) (string, error) {
	workdir, err := gitcmd.StateRoot(workdir)
	if err != nil {
		return "", err
	}
	body, err := readState(workdir, LastBranchFile)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	// readState already treats a committed last-branch as absent. gs hands
	// the name to git (checkout, rebase), so whatever wrote the file, a
	// name that is not a branch name reads as no record too.
	name := strings.TrimSpace(string(body))
	if !ValidBranchName(name) {
		return "", nil
	}
	return name, nil
}

// ErrNoBranch is CurrentBranch's error when HEAD is detached and no gs
// checkout recorded a branch. Callers that word the refusal their own way
// match it with errors.Is.
var ErrNoBranch = errors.New("not on a branch")

// CurrentBranch returns the branch HEAD points at in workdir or, when HEAD is
// detached (a mid-stack gs checkout), the branch recorded in
// .gitstack/last-branch. It returns ErrNoBranch when neither names one.
func CurrentBranch(ctx context.Context, workdir string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", workdir, "symbolic-ref", "--quiet", "--short", "HEAD").Output()
	if err == nil {
		return strings.TrimSpace(string(out)), nil
	}
	if lb, _ := LoadLastBranch(workdir); lb != "" {
		return lb, nil
	}
	return "", ErrNoBranch
}

// SaveLastBranch writes the branch name to .gitstack/last-branch. Also
// ensures the bookkeeping in .gitstack/ is in the repo's info/exclude so the
// sidecar doesn't appear as a dirty path.
func SaveLastBranch(workdir, branch string) error {
	workdir, err := gitcmd.StateRoot(workdir)
	if err != nil {
		return err
	}
	if !ValidBranchName(branch) {
		return fmt.Errorf("manifest: invalid branch %q", branch)
	}
	if err := EnsureStateExcluded(workdir); err != nil {
		return err
	}
	return writeState(workdir, LastBranchFile, []byte(branch+"\n"))
}

// ClearLastBranch removes the sidecar; absent is not an error.
func ClearLastBranch(workdir string) error {
	return clearSidecar(workdir, LastBranchFile)
}

func clearSidecar(workdir, name string) error {
	root, err := gitcmd.StateRoot(workdir)
	if err != nil {
		return err
	}
	return removeState(root, name)
}

func loadJSON[T any](workdir, name string) (*T, error) {
	workdir, err := gitcmd.StateRoot(workdir)
	if err != nil {
		return nil, err
	}
	body, err := readState(workdir, name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: read: %w", name, err)
	}
	var v T
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("%s: parse: %w", name, err)
	}
	return &v, nil
}

func saveJSON[T any](workdir, name string, v *T) error {
	workdir, err := gitcmd.StateRoot(workdir)
	if err != nil {
		return err
	}
	body, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeState(workdir, name, append(body, '\n'))
}

func atomicWrite(path string, body []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		_ = os.Remove(tmpName) // no-op if rename succeeded
	}()
	if _, err := tmp.Write(body); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// EnsureExcluded adds entry (e.g. "/.worktrees/") to the repository's
// machine-local ignore file — <git-common-dir>/info/exclude — unless an
// equivalent line is already present. Idempotent. gs bookkeeping (.gitstack/,
// .worktrees/) is per-clone state that never travels through git, so its
// ignore rule is machine-local too: unlike a working-tree .gitignore there is
// nothing untracked to commit and nothing imposed on collaborators (issue
// #166). Skips silently when workdir isn't a git repo (the manifest still
// saves; the missing exclude just means no ignore protection).
//
// The entry is added with a single O_APPEND write, never a full-file rewrite:
// every worktree shares ONE exclude file, so concurrent gs processes (and
// concurrent human edits to info/exclude) must not clobber each other.
// Concurrent appenders each add their own line — the worst case is a
// duplicated line, which git ignores and hasIgnoreEntry tolerates on later
// reads — and appending never overwrites lines someone else just wrote.
//
// Decision record (issue #166, review R243): gs deliberately no longer writes
// a working-tree .gitignore, which retires the committed-.gitignore
// clone-detection signal — fresh-clone detection falls back to the
// config.toml host match. Teams that want a clone-durable marker can commit
// the same rules to the repo's .gitignore themselves (see README); gs
// tolerates either arrangement.
func EnsureExcluded(workdir, entry string) error {
	path, body, ok, err := readExclude(workdir)
	if err != nil || !ok {
		return err
	}
	if hasIgnoreEntry(body, entry) {
		return nil
	}
	return appendExclude(path, body, []string{entry})
}

// stateExcludeLines ignore everything in Dir except the committed repo config
// beside the bookkeeping (*.toml: policy, checks, owners; PolicyScriptName)
// and the issue templates folder. Order matters: the negations must follow
// the wildcard. The wildcard form (not "/.gitstack/") is what makes the
// negation work: git cannot re-include a file whose parent directory is
// excluded. The policy.star line comes last, as EnsureStateExcluded
// appends it to a clone that has the others.
var stateExcludeLines = []string{"/" + Dir + "/*", "!/" + Dir + "/*.toml", "!/" + Dir + "/" + IssueTemplatesDir + "/", "!/" + Dir + "/" + PolicyScriptName}

// EnsureStateExcluded makes info/exclude ignore gs bookkeeping in Dir while
// leaving repo config (see IsConfigPath) visible, so a new policy.toml shows
// up in `git status` and plain `gs add` stages it.
//
// gs used to exclude the whole directory ("/.gitstack/"), which hid a new
// policy.toml from `gs add` and sent agents reaching for raw `git add -f`.
// That legacy line (or any equivalent spelling) is rewritten in place to the
// new rules. Unlike EnsureExcluded this is a full-file rewrite, done once per
// clone via tempfile + rename; a line another process appends during that
// window can be lost, and gs re-adds its own lines on the next write.
func EnsureStateExcluded(workdir string) error {
	path, body, ok, err := readExclude(workdir)
	if err != nil || !ok {
		return err
	}
	if migrated, changed := migrateStateExclude(body); changed {
		if err := atomicWrite(path, migrated, 0o644); err != nil {
			return fmt.Errorf("exclude: rewrite: %w", err)
		}
		return nil
	}
	have := map[string]bool{}
	scanner := bufio.NewScanner(bytes.NewReader(body))
	for scanner.Scan() {
		have[strings.TrimSpace(scanner.Text())] = true
	}
	if have[stateExcludeLines[0]] {
		// Append the negations this clone lacks, such as the templates line
		// gs added after its first rules.
		var missing []string
		for _, line := range stateExcludeLines[1:] {
			if !have[line] {
				missing = append(missing, line)
			}
		}
		if len(missing) == 0 {
			return nil
		}
		return appendExclude(path, body, missing)
	}
	// Re-append both, even if the negation is already present: a negation
	// that precedes the wildcard re-includes nothing.
	return appendExclude(path, body, stateExcludeLines)
}

// migrateStateExclude replaces every line that excludes the whole of Dir
// with stateExcludeLines (once, at the first such line).
func migrateStateExclude(body []byte) ([]byte, bool) {
	lines := strings.SplitAfter(string(body), "\n")
	var out strings.Builder
	changed := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "!") ||
			strings.Trim(trimmed, "/") != Dir {
			out.WriteString(line)
			continue
		}
		if !changed {
			out.WriteString(strings.Join(stateExcludeLines, "\n") + "\n")
			changed = true
		}
	}
	return []byte(out.String()), changed
}

// IssueTemplatesDir is where in Dir a repo keeps its issue templates,
// Markdown files committed like its config.
const IssueTemplatesDir = "issue_templates"

// PolicyScriptName is the repo's landing policy as code in Dir
// (policyscript.Path), committed like its .toml config.
const PolicyScriptName = "policy.star"

// IsConfigPath reports whether p (repo-relative, slash-separated) is
// committed repo config in Dir (policy.toml, policy.star, the retired
// checks.toml, and the issue templates in issue_templates/ and that folder
// itself) rather than machine-local bookkeeping. Config lives on the base
// branch and changes through reviews like any other file.
func IsConfigPath(p string) bool {
	name, ok := strings.CutPrefix(p, Dir+"/")
	if !ok || name == "" {
		return false
	}
	if t, ok := strings.CutPrefix(name, IssueTemplatesDir); ok {
		md, isFile := strings.CutPrefix(t, "/")
		return t == "" || t == "/" || (isFile && md != "" && !strings.Contains(md, "/") && strings.HasSuffix(md, ".md"))
	}
	return name == PolicyScriptName || (!strings.Contains(name, "/") && strings.HasSuffix(name, ".toml"))
}

// readExclude resolves and reads workdir's info/exclude. ok=false when
// workdir isn't a git repo; a missing file reads as empty.
func readExclude(workdir string) (path string, body []byte, ok bool, err error) {
	workdir, err = gitcmd.StateRoot(workdir)
	if err != nil {
		return "", nil, false, err
	}
	path, ok = excludePath(workdir)
	if !ok {
		return "", nil, false, nil
	}
	body, err = os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return path, nil, true, nil
	}
	if err != nil {
		return "", nil, false, fmt.Errorf("exclude: read: %w", err)
	}
	return path, body, true, nil
}

// appendExclude appends lines to the exclude file at path in one O_APPEND
// write (see EnsureExcluded), starting on a fresh line.
func appendExclude(path string, body []byte, lines []string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("exclude: mkdir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("exclude: open: %w", err)
	}
	chunk := strings.Join(lines, "\n") + "\n"
	if len(body) > 0 && !bytes.HasSuffix(body, []byte{'\n'}) {
		chunk = "\n" + chunk
	}
	if _, err := f.Write([]byte(chunk)); err != nil {
		_ = f.Close()
		return fmt.Errorf("exclude: append: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("exclude: close: %w", err)
	}
	return nil
}

// excludePath resolves <git-common-dir>/info/exclude for workdir without
// shelling out to git: .git may be a directory (primary checkout) or a
// "gitdir: <path>" file (linked worktree); a linked worktree's gitdir carries
// a commondir file pointing at the shared .git, which is where info/exclude
// lives (one write covers every worktree). ok=false when workdir has no .git.
func excludePath(workdir string) (string, bool) {
	_, common, ok := gitDirs(workdir)
	if !ok {
		return "", false
	}
	return filepath.Join(common, "info", "exclude"), true
}

// gitDirs resolves workdir's git dir (its own: a linked worktree's holds
// its index) and the common dir every worktree shares, as excludePath
// describes. ok=false when workdir has no .git.
func gitDirs(workdir string) (gitDir, common string, ok bool) {
	gitPath := filepath.Join(workdir, ".git")
	fi, err := os.Stat(gitPath)
	if err != nil {
		return "", "", false
	}
	gitDir = gitPath
	if !fi.IsDir() {
		body, err := os.ReadFile(gitPath)
		if err != nil {
			return "", "", false
		}
		rest, ok := strings.CutPrefix(strings.TrimSpace(string(body)), "gitdir:")
		if !ok {
			return "", "", false
		}
		gitDir = strings.TrimSpace(rest)
		if !filepath.IsAbs(gitDir) {
			gitDir = filepath.Join(workdir, gitDir)
		}
	}
	common = gitDir
	if body, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
		common = strings.TrimSpace(string(body))
		if !filepath.IsAbs(common) {
			common = filepath.Join(gitDir, common)
		}
	}
	return gitDir, common, true
}

// hasIgnoreEntry reports whether body already carries a line equivalent to
// entry: same path modulo leading/trailing slashes. Comments and negations
// don't count.
func hasIgnoreEntry(body []byte, entry string) bool {
	want := strings.Trim(entry, "/")
	scanner := bufio.NewScanner(bytes.NewReader(body))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "!") {
			continue
		}
		if strings.Trim(line, "/") == want {
			return true
		}
	}
	return false
}

// HasUserChanges reports whether workdir carries uncommitted user changes
// (staged, unstaged or untracked) beyond gitstack's own bookkeeping. It is
// the shared predicate behind the dirty-tree gates (push, cleanup, worktree
// remove); each caller words its own refusal.
func HasUserChanges(ctx context.Context, workdir string) (bool, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", workdir,
		"status", "--porcelain=v1", "--untracked-files=all").Output()
	if err != nil {
		return false, fmt.Errorf("git status: %w", err)
	}
	root := ""
	for _, line := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
		if line == "" {
			continue
		}
		if root == "" {
			if root, err = gitcmd.StateRoot(workdir); err != nil {
				return false, err
			}
		}
		if !isBookkeepingLine(root, line) {
			return true, nil
		}
	}
	return false, nil
}

// isBookkeepingLine reports whether a `git status --porcelain=v1` line refers
// to gitstack's own machine-local bookkeeping rather than user work. root is
// the worktree's state root.
//
// Bookkeeping: paths under .gitstack/ (belt and braces for clones where the
// info/exclude write failed or hasn't happened yet) — except repo config
// (IsConfigPath), which is user work. A collapsed "?? .gitstack/" line hides
// which files it covers, so it counts as user work when the directory holds
// config.
func isBookkeepingLine(root, line string) bool {
	p := porcelainPath(line)
	switch {
	case IsConfigPath(p):
		return false
	case p == Dir || p == Dir+"/":
		configs, _ := filepath.Glob(filepath.Join(root, Dir, "*.toml"))
		if _, err := os.Stat(filepath.Join(root, Dir, PolicyScriptName)); err == nil {
			return false
		}
		return len(configs) == 0
	case strings.HasPrefix(p, Dir+"/"):
		return true
	}
	return false
}

// porcelainPath extracts the path from a `git status --porcelain=v1` line
// ("XY <path>", or "XY <old> -> <new>" for renames).
func porcelainPath(line string) string {
	if len(line) <= 3 {
		return strings.TrimSpace(line)
	}
	path := line[3:]
	if _, after, ok := strings.Cut(path, " -> "); ok {
		path = after
	}
	return strings.Trim(path, `"`)
}

func mergeUnique(existing, additions []string) []string {
	if len(additions) == 0 {
		return existing
	}
	seen := make(map[string]struct{}, len(existing))
	for _, s := range existing {
		seen[s] = struct{}{}
	}
	out := existing
	for _, s := range additions {
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}
