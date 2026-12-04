package repoedit

import (
	"context"
	"crypto/sha1" //nolint:gosec // git's object ids are SHA-1
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/reporead"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

// GetResult is what Get wrote.
type GetResult struct {
	Repo string `json:"repo"`
	Rev  string `json:"rev"`
	// Base is the commit the files are at, which a commit builds on.
	Base    string      `json:"base"`
	Into    string      `json:"into"`
	Files   []GotFile   `json:"files"`
	Skipped []SkipEntry `json:"skipped,omitempty"`
}

// GotFile is one file Get wrote (or found already there, unchanged).
type GotFile struct {
	Path string `json:"path"`
	Mode string `json:"mode"`
	Size int    `json:"size"`
}

// SkipEntry is a path Get left out, and why.
type SkipEntry struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// Get downloads paths (files, or folders with everything in them; "" or
// "." for the whole repo) from rev into dir, at the repo paths they have,
// and records the repo and the commit rev resolved to in dir's MetaFile.
// A folder that already holds files from the same commit gains the new
// ones; one from another commit or repo is refused. A local file that
// differs from the commit's copy is never overwritten. Symlinks and
// submodules are skipped inside a folder and refused when named.
func Get(ctx context.Context, c *reporead.Client, server, rev string, paths []string, dir string) (*GetResult, error) {
	repo := c.Namespace + "/" + c.Name
	meta, err := LoadMeta(dir)
	switch {
	case errors.Is(err, ErrNoMeta):
		meta = nil
	case err != nil:
		return nil, err
	case meta.Repo != repo:
		return nil, fmt.Errorf("%s holds files from %s, not %s; use another folder", dir, meta.Repo, repo)
	}
	root, err := c.Ls(ctx, rev, "")
	if err != nil {
		return nil, err
	}
	base := root.ResolvedSHA
	if meta != nil && meta.Base != base {
		return nil, fmt.Errorf("%s holds files from %s (%s), but %s is now %s; use another folder, or name the commit: gs repo get %s %s ...",
			dir, meta.Rev, short(meta.Base), rev, short(base), repo, meta.Base)
	}
	fresh := meta == nil
	if fresh {
		meta = &Meta{Server: server, Repo: repo, Rev: rev, Base: base}
	}
	g := &getter{c: c, base: base, dir: dir, trees: map[string]*reporead.Tree{"": root},
		res: &GetResult{Repo: repo, Rev: rev, Base: base, Into: dir}}
	// List everything first, so a bad path refuses before any file is
	// written.
	for _, p := range paths {
		p, err := repoPath(p)
		if err != nil {
			return nil, err
		}
		if err := checkNoDotGit(p); err != nil {
			return nil, err
		}
		if err := g.get(ctx, p); err != nil {
			return nil, err
		}
	}
	if fresh {
		// A new record: the folder may hold nothing but files this get
		// writes, so a later commit never mistakes someone else's files
		// for the repo's.
		if err := onlyPlanned(dir, g.seen); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	// Every write goes through dir as an os.Root, so a symlink inside it
	// can never send a file elsewhere.
	if g.root, err = os.OpenRoot(dir); err != nil {
		return nil, err
	}
	defer g.root.Close()
	for _, w := range g.todo {
		if err := g.file(ctx, w.path, w.entry); err != nil {
			return nil, err
		}
	}
	for _, f := range g.res.Files {
		meta.Files = append(meta.Files, f.Path)
	}
	if err := SaveMeta(dir, meta); err != nil {
		return nil, err
	}
	return g.res, nil
}

type getter struct {
	c     *reporead.Client
	base  string
	dir   string
	root  *os.Root
	trees map[string]*reporead.Tree
	res   *GetResult
	// todo are the files to write, once every path is listed.
	todo []pending
	seen map[string]bool
}

type pending struct {
	path  string
	entry *reporead.TreeEntry
}

// add queues one regular file, once.
func (g *getter) add(p string, e *reporead.TreeEntry) {
	if g.seen == nil {
		g.seen = map[string]bool{}
	}
	if !g.seen[p] {
		g.seen[p] = true
		g.todo = append(g.todo, pending{p, e})
	}
}

// get lists the path the caller named ("" is the whole repo) and queues
// its files.
func (g *getter) get(ctx context.Context, p string) error {
	if p == "" {
		return g.walk(ctx, "")
	}
	entry, err := g.entry(ctx, p)
	if err != nil {
		return err
	}
	if entry == nil {
		return fmt.Errorf("%s has no %s", short(g.base), p)
	}
	switch {
	case entry.Kind == "tree":
		return g.walk(ctx, p)
	case !regularMode(entry.Mode):
		return fmt.Errorf("%s is a %s, which gs repo get does not download; use a clone", p, modeName(entry.Mode))
	}
	g.add(p, entry)
	return nil
}

// walk queues everything under the folder p.
func (g *getter) walk(ctx context.Context, p string) error {
	t, err := g.tree(ctx, p)
	if err != nil {
		return err
	}
	for _, e := range t.Entries {
		if err := checkEntryName(p, e.Name); err != nil {
			return err
		}
		child := path.Join(p, e.Name)
		switch {
		case e.Kind == "tree":
			if err := g.walk(ctx, child); err != nil {
				return err
			}
		case !regularMode(e.Mode):
			g.res.Skipped = append(g.res.Skipped, SkipEntry{Path: child, Reason: modeName(e.Mode)})
		default:
			g.add(child, &e)
		}
	}
	return nil
}

// file writes one regular file into the folder.
func (g *getter) file(ctx context.Context, p string, e *reporead.TreeEntry) error {
	if p == MetaFile {
		g.res.Skipped = append(g.res.Skipped, SkipEntry{Path: p, Reason: "same name as gs repo get's own record"})
		return nil
	}
	local, err := localPath(g.dir, p)
	if err != nil {
		return err
	}
	rel := filepath.FromSlash(p)
	if have, err := g.root.ReadFile(rel); err == nil {
		if e.SHA != "" && BlobID(have) == e.SHA {
			g.res.Files = append(g.res.Files, GotFile{Path: p, Mode: e.Mode, Size: len(have)})
			return nil
		}
		return fmt.Errorf("%s already exists and differs from %s's copy; leaving it alone (commit it, or use another folder)", local, short(g.base))
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s: %w", local, err)
	}
	body, err := g.c.Cat(ctx, g.base, p)
	if err != nil {
		return err
	}
	if d := filepath.Dir(rel); d != "." {
		if err := g.root.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("%s: %w", local, err)
		}
	}
	perm := os.FileMode(0o644)
	if e.Mode == "100755" {
		perm = 0o755
	}
	if err := g.root.WriteFile(rel, body, perm); err != nil {
		return fmt.Errorf("%s: %w", local, err)
	}
	g.res.Files = append(g.res.Files, GotFile{Path: p, Mode: e.Mode, Size: len(body)})
	return nil
}

// tree lists the folder p at the base, once.
func (g *getter) tree(ctx context.Context, p string) (*reporead.Tree, error) {
	if t, ok := g.trees[p]; ok {
		return t, nil
	}
	t, err := g.c.Ls(ctx, g.base, p)
	if err != nil {
		return nil, err
	}
	g.trees[p] = t
	return t, nil
}

// entry finds p in its parent folder at the base; nil when absent.
func (g *getter) entry(ctx context.Context, p string) (*reporead.TreeEntry, error) {
	t, err := g.tree(ctx, parent(p))
	if reviewclient.IsErrorCode(err, "path_not_found") || reviewclient.IsErrorCode(err, "not_a_tree") {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	name := path.Base(p)
	for i := range t.Entries {
		if t.Entries[i].Name == name {
			return &t.Entries[i], nil
		}
	}
	return nil, nil
}

// onlyPlanned refuses a folder that holds any file other than the ones in
// planned (repo paths). A missing or empty folder passes.
func onlyPlanned(dir string, planned map[string]bool) error {
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) && p == dir {
			return fs.SkipAll
		}
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		if !planned[filepath.ToSlash(rel)] {
			return fmt.Errorf("%s is not empty and holds files gs repo get did not write (%s); use an empty folder", dir, rel)
		}
		return nil
	})
	return err
}

// localPath is repo path p inside dir. A path that would land outside dir,
// or in a .git folder (see dotGitLike), is refused, whatever the server
// sent.
func localPath(dir, p string) (string, error) {
	rel := filepath.FromSlash(p)
	if !filepath.IsLocal(rel) {
		return "", fmt.Errorf("refusing path %q: it would leave %s", p, dir)
	}
	if err := checkNoDotGit(p); err != nil {
		return "", err
	}
	return filepath.Join(dir, rel), nil
}

// checkEntryName refuses a name the server listed in the folder dir that is
// not one plain path segment, or that git would refuse as a .git folder.
// Checked while listing, so nothing is written for a tree that holds one.
func checkEntryName(dir, name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") {
		return fmt.Errorf("refusing the server's listing of %q: it names an entry %q, which is not a file name", "/"+dir, name)
	}
	return checkNoDotGit(path.Join(dir, name))
}

// checkNoDotGit refuses a repo path with a segment git treats as its own
// .git folder. Writing there could plant git config or hooks in a
// repository the folder sits in, so git itself never checks such a path
// out, and neither does gs repo get.
func checkNoDotGit(p string) error {
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if dotGitLike(seg) {
			return fmt.Errorf("refusing path %q: %q is a name git reserves for its own .git folder", p, seg)
		}
	}
	return nil
}

// dotGitLike reports whether one path segment names a .git folder on some
// filesystem, mirroring git's verify_path checks (is_hfs_dotgit,
// is_ntfs_dotgit): ".git" in any case; HFS+ ignores some invisible code
// points, so they are dropped first; NTFS ignores trailing dots and spaces,
// reads "name:stream" as name, and gives .git the 8.3 short name "git~1".
func dotGitLike(seg string) bool {
	s := strings.ToLower(strings.Map(func(r rune) rune {
		if hfsIgnorable(r) {
			return -1
		}
		return r
	}, seg))
	var rest string
	switch {
	case strings.HasPrefix(s, ".git"):
		rest = s[len(".git"):]
	case strings.HasPrefix(s, "git~1"):
		rest = s[len("git~1"):]
	default:
		return false
	}
	for _, c := range rest {
		if c == ':' {
			return true
		}
		if c != '.' && c != ' ' {
			return false
		}
	}
	return true
}

// hfsIgnorable is the set of code points HFS+ drops when it compares
// names, as git's next_hfs_char lists them.
func hfsIgnorable(r rune) bool {
	switch {
	case r >= 0x200c && r <= 0x200f, // zero-width non-joiner .. right-to-left mark
		r >= 0x202a && r <= 0x202e, // directional embeddings and overrides
		r >= 0x206a && r <= 0x206f, // deprecated format characters
		r == 0xfeff:                // zero-width no-break space
		return true
	}
	return false
}

// repoPath is a path the user named, as a repo path: slashes, no leading
// or trailing slash, "" for the repo root. A path with a ".." segment or
// one that is absolute is refused.
func repoPath(p string) (string, error) {
	clean := strings.Trim(filepath.ToSlash(p), "/")
	if clean == "" || clean == "." {
		return "", nil
	}
	if strings.HasPrefix(filepath.ToSlash(p), "/") || path.Clean(clean) != clean || !filepath.IsLocal(filepath.FromSlash(clean)) {
		return "", fmt.Errorf("%q: name a path inside the repo, relative to its root", p)
	}
	return clean, nil
}

func parent(p string) string {
	if d := path.Dir(p); d != "." {
		return d
	}
	return ""
}

func regularMode(mode string) bool { return mode == "100644" || mode == "100755" }

func modeName(mode string) string {
	switch mode {
	case "120000":
		return "symlink"
	case "160000":
		return "submodule"
	}
	return "file of mode " + mode
}

// BlobID is git's object id for a file with body as its contents.
func BlobID(body []byte) string {
	h := sha1.New() //nolint:gosec // git's object ids are SHA-1
	fmt.Fprintf(h, "blob %d\x00", len(body))
	h.Write(body)
	return fmt.Sprintf("%x", h.Sum(nil))
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
