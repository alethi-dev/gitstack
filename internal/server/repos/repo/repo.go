package repo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

var nameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,62}$`)

func ValidName(name string) bool {
	return nameRe.MatchString(name)
}

// nsRe mirrors users.ValidHandle; duplicated to avoid an internal/users
// import here (and the resulting cycle).
var nsRe = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9]|-[a-z0-9])*$`)

func validNS(ns string) bool {
	if len(ns) == 0 || len(ns) > 39 {
		return false
	}
	return nsRe.MatchString(ns)
}

// Validate checks ns and name, for a caller that names the repo without
// placing it on disk (a gitserver.RepoID).
func Validate(ns, name string) error {
	if !validNS(ns) {
		return errors.New("invalid namespace")
	}
	if !ValidName(name) {
		return errors.New("invalid repo name")
	}
	return nil
}

// IDDir is the directory under the repo root that holds every repo, by
// stable id (#304). It cannot be a namespace: those never start with "@".
const IDDir = "@id"

// Dir returns the bare-repo path of the repo with stable id under root:
// <root>/@id/<last two chars of id>/<id>.git. The id alone places the
// repo, so a rename moves nothing. The fan-out uses the id's last two
// characters because a ULID's first ones are its timestamp, which every
// repo created in the same few years shares. id must be a ULID.
func Dir(root, id string) (string, error) {
	if !ulid.Valid(id) {
		return "", errors.New("invalid repo id")
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	return filepath.Join(rootAbs, IDDir, id[len(id)-2:], id+".git"), nil
}

// IDFromDirName returns the stable id a repo directory under IDDir is
// named for ("<id>.git"), for the walks that take stock of the volume;
// ok is false for anything else.
func IDFromDirName(name string) (id string, ok bool) {
	id, ok = strings.CutSuffix(name, ".git")
	if !ok || !ulid.Valid(id) {
		return "", false
	}
	return id, true
}

// ValidNamespace reports whether ns is a namespace handle: the shape
// users.ValidHandle accepts.
func ValidNamespace(ns string) bool { return validNS(ns) }

// Create initialises an empty bare repo for the repo with stable id (see
// Dir). Its parent directories are created on demand.
func Create(root, id string) error {
	return CreateWithOptions(root, id, CreateOptions{})
}

type CreateOptions struct {
	Commit gitcmd.CommitOptions
	Seed   bool
}

// ErrDirExists is returned by CreateWithOptions when the bare-repo path is
// already occupied. `git init --bare` on an existing repository is
// non-destructive — it would silently ADOPT whatever history sits there —
// so creating over a leftover directory (a crashed deletion, an orphan from
// before #133, a manual copy) must refuse instead of handing the old
// content to the new repo's owner. Recovery is operator-side: inspect and
// delete or move the directory.
var ErrDirExists = errors.New("bare repo directory already exists")

func CreateWithOptions(root, id string, opts CreateOptions) error {
	p, err := Dir(root, id)
	if err != nil {
		return err
	}
	if _, err := os.Stat(p); err == nil {
		return fmt.Errorf("%s: %w", p, ErrDirExists)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat %s: %w", p, err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return fmt.Errorf("mkdir: %w", err)
	}
	ctx := context.Background()
	if err := gitcmd.Command(ctx, gitcmd.Options{}, "init", "--bare", "--initial-branch=main", p).Run(); err != nil {
		return fmt.Errorf("git init: %w", err)
	}
	if !opts.Seed {
		return nil
	}
	return Seed(ctx, p, opts.Commit)
}

// Seed gives the empty bare repo at p its initial commit, an empty tree,
// on refs/heads/main, made with commit's identity and signing. Under a
// write lease (ctx) the branch's update goes through the commit step like
// any other ref change.
func Seed(ctx context.Context, p string, commit gitcmd.CommitOptions) error {
	// The identity and GIT_DIR are the only operation-specific variables added
	// on top of the runner's sanitized base environment.
	extraEnv := append(committerEnv(commit.Identity), "GIT_DIR="+p)

	mktree := gitcmd.Command(ctx, gitcmd.Options{Env: extraEnv}, "mktree")
	mktree.Stdin = strings.NewReader("")
	var treeStdout, treeStderr bytes.Buffer
	mktree.Stdout = &treeStdout
	mktree.Stderr = &treeStderr
	if err := mktree.Run(); err != nil {
		return fmt.Errorf("mktree: %w\n%s", err, treeStderr.String())
	}
	treeSHA := strings.TrimSpace(treeStdout.String())

	// Signing config is threaded through as -c global options so explicitly
	// configured signing is preserved even though ambient config is pinned off.
	commitArgs := gitcmd.WithSigningConfig(nil, commit.Signing)
	commitArgs = append(commitArgs, "commit-tree")
	commitArgs = append(commitArgs, gitcmd.CommitTreeSignArgs(commit.Signing)...)
	commitArgs = append(commitArgs, treeSHA)
	commitSHA, err := runCmdInput(ctx, extraEnv, "initial commit\n", commitArgs...)
	if err != nil {
		return fmt.Errorf("commit-tree: %w\n%s", err, commitSHA)
	}

	updateRef := gitcmd.Command(ctx, gitcmd.Options{Env: extraEnv}, "update-ref", "refs/heads/main", commitSHA)
	if out, err := updateRef.CombinedOutput(); err != nil {
		return fmt.Errorf("update-ref: %w\n%s", err, out)
	}
	return nil
}

func committerEnv(identity gitcmd.Identity) []string {
	identity = identity.WithFallback(gitcmd.Identity{
		AuthorName:     "gitstack",
		AuthorEmail:    "noreply@gitstack.local",
		CommitterName:  "gitstack",
		CommitterEmail: "noreply@gitstack.local",
	})
	return gitcmd.Env(nil, identity)
}

func runCmdInput(ctx context.Context, extraEnv []string, stdin string, args ...string) (string, error) {
	cmd := gitcmd.Command(ctx, gitcmd.Options{Env: extraEnv}, args...)
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		return strings.TrimSpace(stdout.String() + stderr.String()), err
	}
	return strings.TrimSpace(stdout.String()), nil
}

// importedRefPrefixes are the only ref namespaces an imported repository
// keeps. Everything else the source carried (refs/pull/*, refs/remotes/*,
// and above all refs/gitstack/* and refs/reviews/*, which would read as
// this forge's own pins and manifests) is foreign to this forge.
var importedRefPrefixes = []string{"refs/heads/", "refs/tags/"}

// PruneForeignRefs deletes every ref in bare outside refs/heads/* and
// refs/tags/*. Both GitHub import paths clone with --mirror, which copies
// every ref namespace of the source verbatim; a review meta ref pushed to
// the source before import would otherwise be trusted as a review record.
// Run it on the temp clone before it is renamed into the repo root, so a
// repo is never served with foreign refs even briefly. Symbolic refs are
// deleted as themselves (--no-deref), never through their target, so a
// stray refs/remotes/origin/HEAD cannot take refs/heads/<default> with it.
// Returns the refs it removed.
func PruneForeignRefs(ctx context.Context, bare string) ([]string, error) {
	list := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "for-each-ref", "--format=%(refname)")
	var stdout, stderr bytes.Buffer
	list.Stdout = &stdout
	list.Stderr = &stderr
	if err := list.Run(); err != nil {
		return nil, fmt.Errorf("for-each-ref: %w\n%s", err, stderr.String())
	}
	var foreign []string
	for _, ref := range strings.Split(stdout.String(), "\n") {
		ref = strings.TrimSpace(ref)
		if ref == "" || keptImportedRef(ref) {
			continue
		}
		foreign = append(foreign, ref)
	}
	if len(foreign) == 0 {
		return nil, nil
	}
	var in strings.Builder
	for _, ref := range foreign {
		in.WriteString("delete " + ref + "\n")
	}
	del := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "update-ref", "--no-deref", "--stdin")
	del.Stdin = strings.NewReader(in.String())
	if out, err := del.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("update-ref --stdin: %w\n%s", err, out)
	}
	return foreign, nil
}

func keptImportedRef(ref string) bool {
	// A branch named like a lane key ("@<ulid>/<branch>") is dropped: as an
	// owner branch it would collide with a contributor's lane.
	if strings.HasPrefix(ref, "refs/heads/@") {
		return false
	}
	for _, p := range importedRefPrefixes {
		if strings.HasPrefix(ref, p) {
			return true
		}
	}
	return false
}
