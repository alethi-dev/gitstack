package main

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"testing/fstest"

	"github.com/alethi-dev/gitstack/changelog"
)

// entryFileRe is a changelog entry's file name, YYYY-MM-DD-<slug>.md; the
// second group is its slug.
var entryFileRe = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})-(.+)\.md$`)

// NewEntryFiles are the entry files in after whose slug no file in before
// has: the entries a deploy from before to after puts on the site. Slugs,
// not file names, so an entry whose date was corrected is not new again.
// Other files are ignored. The result keeps after's order.
func NewEntryFiles(before, after []string) []string {
	had := map[string]bool{}
	for _, name := range before {
		if m := entryFileRe.FindStringSubmatch(name); m != nil {
			had[m[2]] = true
		}
	}
	var out []string
	for _, name := range after {
		if m := entryFileRe.FindStringSubmatch(name); m != nil && !had[m[2]] {
			out = append(out, name)
		}
	}
	return out
}

// WebOnly keeps the entries with surface web. An entry with surface both
// is announced with the gs release that ships it, which follows the
// deploy (a release refuses a commit gitstack.sh does not run yet), so it
// is not announced twice.
func WebOnly(entries []changelog.Entry) []changelog.Entry {
	var out []changelog.Entry
	for _, e := range entries {
		if e.Surface == changelog.SurfaceWeb {
			out = append(out, e)
		}
	}
	return out
}

// gitRepo reads a clone's history.
type gitRepo struct{ dir string }

func (g gitRepo) git(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = g.dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

// changelogFiles lists the file names in changelog/ at rev; none when rev
// has no changelog/.
func (g gitRepo) changelogFiles(ctx context.Context, rev string) ([]string, error) {
	out, err := g.git(ctx, "ls-tree", "-z", "--name-only", "--end-of-options", rev, "--", "changelog/")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, p := range strings.Split(string(out), "\x00") {
		if name, ok := strings.CutPrefix(p, "changelog/"); ok && name != "" {
			names = append(names, name)
		}
	}
	return names, nil
}

// deployEntries are the web entries present at to but not at from, parsed
// and validated as the site parses them, newest first.
func deployEntries(ctx context.Context, g gitRepo, from, to string) ([]changelog.Entry, error) {
	before, err := g.changelogFiles(ctx, from)
	if err != nil {
		return nil, fmt.Errorf("listing the changelog at %s: %w", from, err)
	}
	after, err := g.changelogFiles(ctx, to)
	if err != nil {
		return nil, fmt.Errorf("listing the changelog at %s: %w", to, err)
	}
	files := fstest.MapFS{}
	for _, name := range NewEntryFiles(before, after) {
		raw, err := g.git(ctx, "cat-file", "blob", to+":changelog/"+name)
		if err != nil {
			return nil, fmt.Errorf("reading changelog/%s at %s: %w", name, to, err)
		}
		files[name] = &fstest.MapFile{Data: raw}
	}
	entries, err := changelog.Load(files)
	if err != nil {
		return nil, fmt.Errorf("the changelog at %s: %w", to, err)
	}
	return WebOnly(entries), nil
}
