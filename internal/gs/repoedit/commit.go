package repoedit

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"unicode/utf8"

	"github.com/alethi-dev/gitstack/internal/gs/reporead"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

// CommitOptions is one `gs repo commit`.
type CommitOptions struct {
	// Dir is the folder `gs repo get` filled.
	Dir string
	// Branch is where the commit goes; "" reuses the branch the folder's
	// last commit went to.
	Branch  string
	Message string
	// NewReview opens a review with the commit, titled Title (or the
	// message's first line).
	NewReview bool
	Title     string
	// Deletes are repo paths to delete.
	Deletes []string
	// Adds are repo paths of files in Dir to send that get did not
	// download (new files).
	Adds []string
}

// CommitResult is the server's answer plus what was sent.
type CommitResult struct {
	Repo          string           `json:"repo"`
	Commit        string           `json:"commit"`
	Branch        string           `json:"branch"`
	Base          string           `json:"base"`
	CreatedBranch bool             `json:"created_branch"`
	Review        *CommittedReview `json:"review"`
	Files         []SentFile       `json:"files"`
	// Warning is set when the commit is on the branch but the server could
	// not record it on its review.
	Warning string `json:"warning,omitempty"`
	// Missing are files get downloaded that are gone from the folder and
	// were not named with --delete: they were left as they are.
	Missing []string `json:"missing,omitempty"`
	// Untracked are files in the folder that get did not download and no
	// --add named: they were not sent.
	Untracked []string `json:"untracked,omitempty"`
}

// CommittedReview is the review the commit opened or extended.
type CommittedReview struct {
	ReviewID string `json:"review_id"`
	Patchset int    `json:"patchset"`
	Kind     string `json:"kind"`
	Created  bool   `json:"created"`
	URL      string `json:"url"`
}

// SentFile is one file the commit wrote or deleted.
type SentFile struct {
	Path   string `json:"path"`
	Action string `json:"action"` // "write" or "delete"
}

// The POST .../commits request (docs/api/commits.md).
type commitRequest struct {
	Branch    string       `json:"branch"`
	Base      string       `json:"base"`
	Message   string       `json:"message"`
	NewReview bool         `json:"new_review,omitempty"`
	Title     string       `json:"title,omitempty"`
	Files     []commitFile `json:"files"`
}

type commitFile struct {
	Path     string  `json:"path"`
	Content  *string `json:"content,omitempty"`
	Encoding string  `json:"encoding,omitempty"`
	Delete   bool    `json:"delete,omitempty"`
}

// Commit sends the files get downloaded into o.Dir (and those o.Adds
// names) that differ from the folder's base commit, plus o.Deletes, and records the new commit as the folder's base,
// so the next commit builds on it. A deleted file still in the folder is
// removed from it once the commit is in. A file is compared by its git blob id
// against the base's listing of its folder, so unchanged files are never
// sent.
func Commit(ctx context.Context, c *reporead.Client, api *reviewclient.Client, o CommitOptions) (*CommitResult, error) {
	repo := c.Namespace + "/" + c.Name
	meta, err := LoadMeta(o.Dir)
	if errors.Is(err, ErrNoMeta) {
		return nil, fmt.Errorf("%s was not filled by gs repo get (no %s); run gs repo get %s <rev> <path>... --into %s first", o.Dir, MetaFile, repo, o.Dir)
	}
	if err != nil {
		return nil, err
	}
	if meta.Repo != repo {
		return nil, fmt.Errorf("%s holds files from %s, not %s", o.Dir, meta.Repo, repo)
	}
	branch := o.Branch
	if branch == "" {
		branch = meta.Branch
	}
	if branch == "" {
		return nil, errors.New("name the branch to commit to with --branch")
	}

	d := &differ{c: c, base: meta.Base, trees: map[string]*reporead.Tree{}}
	deletes := map[string]bool{}
	for _, p := range o.Deletes {
		rp, err := repoPath(p)
		if err != nil || rp == "" {
			return nil, fmt.Errorf("--delete %q: name a file inside the repo, relative to its root", p)
		}
		deletes[rp] = true
	}
	// Only the files get downloaded, and those named with --add, are
	// candidates: anything else in the folder (an editor backup, a .env)
	// is listed as untracked and never sent.
	tracked := map[string]bool{}
	for _, p := range meta.Files {
		tracked[p] = true
	}
	for _, p := range o.Adds {
		rp, err := repoPath(p)
		if err != nil || rp == "" || rp == MetaFile {
			return nil, fmt.Errorf("--add %q: name a file inside the folder, by its repo path", p)
		}
		if deletes[rp] {
			return nil, fmt.Errorf("%s is named with both --add and --delete", rp)
		}
		tracked[rp] = true
	}
	root, err := os.OpenRoot(o.Dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	var files []commitFile
	var sent []SentFile
	var missing []string
	present := map[string]bool{}
	for _, p := range slices.Sorted(maps.Keys(tracked)) {
		if deletes[p] {
			continue
		}
		local := filepath.Join(o.Dir, filepath.FromSlash(p))
		info, err := root.Lstat(filepath.FromSlash(p))
		switch {
		case errors.Is(err, fs.ErrNotExist) && slices.Contains(o.Adds, p):
			return nil, fmt.Errorf("--add %s: %s has no such file", p, o.Dir)
		case errors.Is(err, fs.ErrNotExist):
			missing = append(missing, p)
			continue
		case err != nil:
			return nil, err
		case info.Mode()&fs.ModeSymlink != 0:
			return nil, fmt.Errorf("%s is a symlink; gs repo commit sends regular files only", local)
		case !info.Mode().IsRegular():
			return nil, fmt.Errorf("%s is not a regular file", local)
		}
		present[p] = true
		body, err := root.ReadFile(filepath.FromSlash(p))
		if err != nil {
			return nil, err
		}
		changed, err := d.changed(ctx, p, body)
		if err != nil {
			return nil, err
		}
		if !changed {
			continue
		}
		f := commitFile{Path: p}
		if utf8.Valid(body) {
			s := string(body)
			f.Content = &s
		} else {
			s := base64.StdEncoding.EncodeToString(body)
			f.Content, f.Encoding = &s, "base64"
		}
		files = append(files, f)
		sent = append(sent, SentFile{Path: p, Action: "write"})
	}
	for _, p := range slices.Sorted(maps.Keys(deletes)) {
		if _, err := root.Lstat(filepath.FromSlash(p)); err == nil {
			present[p] = true
		}
		files = append(files, commitFile{Path: p, Delete: true})
		sent = append(sent, SentFile{Path: p, Action: "delete"})
	}
	untracked, err := untrackedFiles(o.Dir, tracked, deletes)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("nothing to commit: no file get downloaded (or --add names) differs from %s, and no --delete", short(meta.Base))
	}

	var resp struct {
		Commit        string           `json:"commit"`
		Branch        string           `json:"branch"`
		Base          string           `json:"base"`
		CreatedBranch bool             `json:"created_branch"`
		Review        *CommittedReview `json:"review"`
		Warning       string           `json:"warning"`
	}
	err = api.Do(ctx, http.MethodPost, "/repos/"+url.PathEscape(c.Namespace)+"/"+url.PathEscape(c.Name)+"/commits", commitRequest{
		Branch: branch, Base: meta.Base, Message: o.Message, NewReview: o.NewReview, Title: o.Title, Files: files,
	}, &resp)
	if err != nil {
		return nil, explainCommit(c, err, o.Dir, branch)
	}

	// The folder now holds the new commit's files.
	for p := range deletes {
		if present[p] {
			_ = root.Remove(filepath.FromSlash(p))
		}
	}
	meta.Base, meta.Rev, meta.Branch = resp.Commit, branch, branch
	for _, s := range sent {
		if s.Action == "write" {
			meta.Files = append(meta.Files, s.Path)
		}
	}
	meta.Files = slices.DeleteFunc(meta.Files, func(p string) bool { return deletes[p] })
	if err := SaveMeta(o.Dir, meta); err != nil {
		return nil, fmt.Errorf("committed %s, but recording it in %s failed: %w", resp.Commit, MetaFile, err)
	}
	return &CommitResult{
		Repo: repo, Commit: resp.Commit, Branch: resp.Branch, Base: resp.Base, CreatedBranch: resp.CreatedBranch,
		Review: resp.Review, Warning: resp.Warning, Files: sent, Missing: missing, Untracked: untracked,
	}, nil
}

// untrackedFiles lists the files in dir that are neither tracked nor
// deleted: what commit leaves out.
func untrackedFiles(dir string, tracked, deletes map[string]bool) ([]string, error) {
	var out []string
	err := filepath.WalkDir(dir, func(local string, de fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, local)
		if err != nil {
			return err
		}
		p := filepath.ToSlash(rel)
		switch {
		case de.IsDir() && de.Name() == ".git":
			return fs.SkipDir
		case de.IsDir(), p == MetaFile, p == MetaFile+".tmp", tracked[p], deletes[p]:
			return nil
		}
		out = append(out, p)
		return nil
	})
	return out, err
}

// explainCommit words a refused commit, with what to do for the refusals
// the folder can fix.
func explainCommit(c *reporead.Client, err error, dir, branch string) error {
	err = c.Explain(err)
	switch {
	case reviewclient.IsErrorCode(err, "branch_moved"):
		return fmt.Errorf("%w\nThe files in %s are older than %s. Get them again into a new folder (gs repo get %s/%s %s <path>... --into <dir>), redo the edit there, and commit from that folder",
			err, dir, branch, c.Namespace, c.Name, branch)
	case reviewclient.IsErrorCode(err, "mid_stack"):
		return fmt.Errorf("%w\nCommit on top of the stack instead, or edit the lower review from a clone", err)
	}
	return err
}

// differ tells whether a local file differs from the base, listing each
// folder of the base once.
type differ struct {
	c     *reporead.Client
	base  string
	trees map[string]*reporead.Tree
}

func (d *differ) changed(ctx context.Context, p string, body []byte) (bool, error) {
	dir := parent(p)
	t, ok := d.trees[dir]
	if !ok {
		var err error
		t, err = d.c.Ls(ctx, d.base, dir)
		switch {
		case reviewclient.IsErrorCode(err, "path_not_found"):
			t = &reporead.Tree{} // a new folder
		case reviewclient.IsErrorCode(err, "not_a_tree"):
			return false, fmt.Errorf("%s: %s is a file in %s, so nothing can go under it", p, dir, short(d.base))
		case err != nil:
			return false, err
		}
		d.trees[dir] = t
	}
	name := path.Base(p)
	for _, e := range t.Entries {
		if e.Name != name {
			continue
		}
		switch {
		case e.Kind == "tree":
			return false, fmt.Errorf("%s is a folder in %s, not a file", p, short(d.base))
		case !regularMode(e.Mode):
			return false, fmt.Errorf("%s is a %s in %s; edit it from a clone", p, modeName(e.Mode), short(d.base))
		}
		return e.SHA != BlobID(body), nil
	}
	return true, nil
}
