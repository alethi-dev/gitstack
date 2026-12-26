package refs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
)

// HashObject writes body as a blob into the bare repo and returns its SHA.
// Equivalent to `git hash-object -w --stdin`. Idempotent.
func HashObject(ctx context.Context, bare string, body []byte) (string, error) {
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "hash-object", "-w", "--stdin")
	cmd.Stdin = bytes.NewReader(body)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("hash-object: %w\n%s", err, stderr.String())
	}
	return strings.TrimSpace(stdout.String()), nil
}

// TreeEntryType is the git object type of a tree entry.
type TreeEntryType string

const (
	// TreeEntryBlob is a file entry. The zero-value Type resolves to blob, so
	// existing callers that only set Name/Mode/SHA keep working unchanged.
	TreeEntryBlob TreeEntryType = "blob"
	// TreeEntryTree is a subdirectory entry pointing at another tree object.
	TreeEntryTree TreeEntryType = "tree"
)

type TreeEntry struct {
	Name string
	Mode string // default: 100644 for blobs, 040000 for trees
	SHA  string
	Type TreeEntryType // default: TreeEntryBlob
}

var treeEntryNameRe = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

// MakeTree builds a tree from the given entries via `git mktree`.
func MakeTree(ctx context.Context, bare string, entries []TreeEntry) (string, error) {
	if len(entries) == 0 {
		return "", fmt.Errorf("mktree: empty entries")
	}
	var buf bytes.Buffer
	for _, e := range entries {
		if e.Name == "." || e.Name == ".." || !treeEntryNameRe.MatchString(e.Name) {
			return "", fmt.Errorf("invalid tree entry name %q", e.Name)
		}
		typ := e.Type
		if typ == "" {
			typ = TreeEntryBlob
		}
		if typ != TreeEntryBlob && typ != TreeEntryTree {
			return "", fmt.Errorf("invalid tree entry type %q for %q", e.Type, e.Name)
		}
		if e.Mode == "" {
			if typ == TreeEntryTree {
				e.Mode = "040000"
			} else {
				e.Mode = "100644"
			}
		}
		fmt.Fprintf(&buf, "%s %s %s\t%s\n", e.Mode, typ, e.SHA, e.Name)
	}
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "mktree")
	cmd.Stdin = &buf
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("mktree: %w\n%s", err, errb.String())
	}
	return strings.TrimSpace(out.String()), nil
}

type CommitTreeArgs struct {
	Tree           string
	Parent         string
	AuthorName     string
	AuthorEmail    string
	AuthorWhen     string
	CommitterName  string
	CommitterEmail string
	CommitterWhen  string
	Message        string
}

// CommitTree creates a commit object via `git commit-tree`, with author and
// committer identity supplied via environment so ambient git config is never
// consulted.
func CommitTree(ctx context.Context, bare string, a CommitTreeArgs) (string, error) {
	if a.Tree == "" {
		return "", fmt.Errorf("commit-tree: empty tree sha")
	}
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare, Env: []string{
		"GIT_AUTHOR_NAME=" + a.AuthorName,
		"GIT_AUTHOR_EMAIL=" + a.AuthorEmail,
		"GIT_AUTHOR_DATE=" + a.AuthorWhen,
		"GIT_COMMITTER_NAME=" + a.CommitterName,
		"GIT_COMMITTER_EMAIL=" + a.CommitterEmail,
		"GIT_COMMITTER_DATE=" + a.CommitterWhen,
	}}, "commit-tree", a.Tree)
	if a.Parent != "" {
		cmd.Args = append(cmd.Args, "-p", a.Parent)
	}
	cmd.Stdin = strings.NewReader(a.Message + "\n")
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("commit-tree: %w\n%s", err, errb.String())
	}
	return strings.TrimSpace(out.String()), nil
}

// ErrNonFastForward signals that update-ref was rejected because the caller's
// expectedOld did not match the on-disk ref.
var ErrNonFastForward = errors.New("update-ref: non-fast-forward")

// ErrRefContention signals that update-ref CAS lost too many times in a row.
// Callers map this to HTTP 409 with code "ref_contention".
var ErrRefContention = errors.New("ref contention: max retries exceeded")

// zeroOID is the SHA-1 all-zeros object ID. Passed as the expected-old value
// to `git update-ref` to assert "must not exist" on ref creation.
//
// SHA-256 repos use a different zero OID; M5 is SHA-1 only by design.
const zeroOID = "0000000000000000000000000000000000000000"

// UpdateRef advances refName from expectedOld to newSHA atomically. If
// expectedOld is empty, the ref must not yet exist (creation case).
func UpdateRef(ctx context.Context, bare, refName, newSHA, expectedOld string) error {
	old := expectedOld
	if old == "" {
		old = zeroOID
	}
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "update-ref", refName, newSHA, old)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		s := stderr.String()
		// "cannot lock ref" is the universal phrasing for CAS contention from
		// git 2.20+ onward. Other phrasings ("is at", "reference already
		// exists") have appeared in patches and are version-dependent — don't
		// match on them; they risk classifying real errors as contention.
		if strings.Contains(s, "cannot lock ref") {
			return ErrNonFastForward
		}
		return fmt.Errorf("update-ref: %w\n%s", err, s)
	}
	return nil
}

// ForceUpdateRef points refName at newSHA unconditionally (no compare-and-swap
// on the previous value). Admission rule: a caller must own the ref outright
// and re-derive its content from an authoritative record on every write, so
// last-writer-wins is correct. Two kinds of writer qualify today:
// external-source reconcile paths (e.g. the GitHub PR sync rewriting a gh-pr
// manifest from the PR's upstream state) and patchset GC pins (see
// store.WritePatchsetPin — idempotent ApplyJournal re-runs and retried
// rebases must be able to overwrite an existing pin); CAS writers should use
// UpdateRef.
func ForceUpdateRef(ctx context.Context, bare, refName, newSHA string) error {
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "update-ref", refName, newSHA)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("update-ref: %w\n%s", err, stderr.String())
	}
	return nil
}

// RefTarget is one ref and the full object id it is to point at.
type RefTarget struct {
	Ref string
	SHA string
}

// ForceUpdateRefs is ForceUpdateRef for several refs in one transaction:
// all of them move or none does. A ref transaction on a served repo costs
// one commit to storage however many refs it moves, so refs written
// together go through here rather than one at a time. No ref may appear
// twice. With no targets it does nothing.
func ForceUpdateRefs(ctx context.Context, bare string, targets []RefTarget) error {
	if len(targets) == 0 {
		return nil
	}
	var in bytes.Buffer
	for _, t := range targets {
		// An empty id would delete the ref, and a line break in either
		// would start a command of its own.
		if t.SHA == "" || strings.ContainsAny(t.Ref+t.SHA, " \n\x00") {
			return fmt.Errorf("update-ref: bad target %q for %q", t.SHA, t.Ref)
		}
		fmt.Fprintf(&in, "update %s %s\n", t.Ref, t.SHA)
	}
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "update-ref", "--stdin")
	cmd.Stdin = &in
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("update-ref: %w\n%s", err, stderr.String())
	}
	return nil
}

// DeleteRef removes refName. Deleting a ref that does not exist is a no-op
// (git update-ref -d without an old-value succeeds on an absent ref).
func DeleteRef(ctx context.Context, bare, refName string) error {
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "update-ref", "-d", refName)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("update-ref -d: %w\n%s", err, stderr.String())
	}
	return nil
}
