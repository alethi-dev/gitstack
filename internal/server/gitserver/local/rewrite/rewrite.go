// Package rewrite checks a history rewrite that a repo owner uploaded
// (docs/design/2026-12-26-rewrite-landed-history.md, "What the server
// verifies"). It reads the repo as it is, unpacks the upload into a
// scratch repo, and decides whether the new history is the old one with
// some content changed and nothing else. It takes no lock and writes
// nothing outside the scratch folder.
package rewrite

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// The codes of a Refusal.
const (
	CodeRefsMoved       = "refs_moved"
	CodeMapInvalid      = "commit_map_invalid"
	CodeCommitUnmapped  = "commit_unmapped"
	CodeCommitDropped   = "commit_dropped"
	CodeCommitMissing   = "commit_missing"
	CodeHistoryChanged  = "history_changed"
	CodeTagInvalid      = "tag_invalid"
	CodeBundleInvalid   = "bundle_invalid"
	CodeNothingToChange = "nothing_changed"
)

// Refusal is an upload the server does not take. Items names what it is
// about (refs or commits), at most maxItems of them.
type Refusal struct {
	Code, Message string
	Items         []string
}

const maxItems = 20

func (r *Refusal) Error() string {
	if len(r.Items) == 0 {
		return r.Message
	}
	return r.Message + ": " + strings.Join(r.Items, ", ")
}

func refuse(code, message string, items ...string) error {
	return &Refusal{Code: code, Message: message, Items: items[:min(len(items), maxItems)]}
}

// ParseCommitMap reads the commit-map file git filter-repo writes: an old
// and a new commit id on each line, under a header line. A dropped commit
// has a new id of zeros, which is kept as it is.
func ParseCommitMap(r io.Reader) (map[string]string, error) {
	out := map[string]string{}
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		f := strings.Fields(sc.Text())
		if len(f) == 0 || (n == 1 && len(f) == 2 && f[0] == "old" && f[1] == "new") {
			continue
		}
		if len(f) != 2 || !store.ValidSHA(f[0]) || !store.ValidSHA(f[1]) {
			return nil, refuse(CodeMapInvalid, fmt.Sprintf("line %d of the commit map is not an old and a new commit id", n))
		}
		if to, ok := out[f[0]]; ok && to != f[1] {
			return nil, refuse(CodeMapInvalid, "the commit map gives one commit two new ids", f[0])
		}
		out[f[0]] = f[1]
	}
	if err := sc.Err(); err != nil {
		return nil, refuse(CodeMapInvalid, "the commit map cannot be read: "+err.Error())
	}
	return out, nil
}

// Input is one upload and the repo it is for.
type Input struct {
	// Repo is a folder with the repo as it is, and Refs its refs.
	Repo string
	Refs map[string]string
	// Head is the default branch.
	Head string
	// Scratch is where the new repo is made. It must not exist.
	Scratch string
	// Bundle is the uploaded bundle file, and Commits its commit map.
	Bundle  string
	Commits map[string]string
	// Lease is the value of each ref the owner started from.
	Lease map[string]string
	// OpenStacks are the manifest refs of stacks with an open review.
	OpenStacks []string
}

// Result is a verified rewrite. Its Scratch repo holds the new history
// under the refs the repo is to have.
type Result struct {
	// Refs are the new repo's refs.
	Refs map[string]string
	// Commits maps each old commit whose id changed to its new one.
	Commits map[string]string
	// Removed is every object the old refs reach and the new ones do not,
	// and RemovedBlobs the files among them that must not come back. The
	// empty file is not one: it says nothing, and most repos add one again.
	Removed      map[string]bool
	RemovedBlobs []string
	Report       Report

	in Input
}

// Report is what the owner reads before confirming.
type Report struct {
	Commits        int    `json:"commits"`
	Rewritten      int    `json:"rewritten"`
	FirstRewritten string `json:"first_rewritten"`
	// Files are the paths whose content changed in some commit, most
	// commits first; FileCount counts them all.
	Files     []ChangedFile `json:"files"`
	FileCount int           `json:"file_count"`
	// Refs are the branches and tags that move.
	Refs []MovedRef `json:"refs"`
	// Authors, Dates and Messages count the commits whose author or
	// committer, dates or message differ; Unsigned those that lost a
	// signature.
	Authors  int `json:"authors"`
	Dates    int `json:"dates"`
	Messages int `json:"messages"`
	Unsigned int `json:"unsigned"`
	// Blocking are the open stacks built on commits that change.
	Blocking []string `json:"blocking,omitempty"`
	// LeftBehind are refs GitStack does not know, which the new repo will
	// not have.
	LeftBehind []string `json:"left_behind,omitempty"`
}

// ChangedFile is one path of a Report.
type ChangedFile struct {
	Path    string `json:"path"`
	Commits int    `json:"commits"`
}

// MovedRef is one branch or tag of a Report. SameFiles is set when the new
// commit has the same files as the old one.
type MovedRef struct {
	Name      string `json:"name"`
	Old       string `json:"old"`
	New       string `json:"new"`
	SameFiles bool   `json:"same_files"`
}

// maxReportFiles bounds Report.Files.
const maxReportFiles = 200

// What a rewrite does with a ref.
type rule int

const (
	leave   rule = iota // internal, and made again when it is needed
	unknown             // not one of GitStack's: left behind, and reported
	mapped
	manifest
)

func ruleOf(ref string) rule {
	switch {
	case strings.HasPrefix(ref, "refs/heads/"), strings.HasPrefix(ref, "refs/tags/"), strings.HasPrefix(ref, "refs/lanes/"):
		return mapped
	case strings.HasPrefix(ref, "refs/gitstack/reviews/") && strings.Contains(ref, "/patchsets/"):
		return mapped
	case stackBranch(ref) != "":
		return manifest
	case strings.HasPrefix(ref, "refs/gitstack/"):
		return leave
	}
	return unknown
}

// stackBranch is the branch ref of the stack whose manifest ref is; "" for
// any other ref.
func stackBranch(ref string) string {
	name, ok := strings.CutSuffix(ref, "/manifest")
	if !ok {
		return ""
	}
	if b, ok := strings.CutPrefix(name, "refs/gitstack/branches/"); ok {
		return "refs/heads/" + b
	}
	if b, ok := strings.CutPrefix(name, "refs/gitstack/lanes/"); ok {
		return "refs/lanes/" + b
	}
	return ""
}

// Leased returns the refs of refs an upload has to hold a lease on: every
// one whose value the new history is computed from.
func Leased(refs map[string]string) map[string]string {
	out := map[string]string{}
	for name, oid := range refs {
		if r := ruleOf(name); r == mapped || r == manifest {
			out[name] = oid
		}
	}
	return out
}

// Moved lists the leased refs whose value is not the lease's any more,
// refs made or deleted since included.
func Moved(refs, lease map[string]string) []string {
	now := Leased(refs)
	var out []string
	for name, oid := range now {
		if lease[name] != oid {
			out = append(out, name)
		}
	}
	for name := range Leased(lease) {
		if _, ok := now[name]; !ok {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// Verify checks one upload. A Refusal says what the owner has to change;
// any other error is the server's.
func Verify(ctx context.Context, in Input) (*Result, error) {
	if moved := Moved(in.Refs, in.Lease); len(moved) > 0 {
		return nil, refuse(CodeRefsMoved, "the repo changed after the rewrite was prepared", moved...)
	}
	bundled, err := unbundle(ctx, in)
	if err != nil {
		return nil, err
	}
	v := &verifier{in: in, bundled: bundled, res: &Result{in: in, Refs: map[string]string{}, Commits: map[string]string{}}}
	for _, step := range []func(context.Context) error{v.readOld, v.checkMap, v.checkNew, v.mapRefs, v.writeRefs, v.fsck, v.findRemoved, v.report} {
		if err := step(ctx); err != nil {
			return nil, err
		}
	}
	return v.res, nil
}

type verifier struct {
	in      Input
	bundled map[string]string // the bundle's own refs
	res     *Result

	peeled   map[string]string // mapped ref to the commit it names
	order    []string          // old commits, parents first
	old, new map[string]commit
}

// unbundle makes the scratch repo and unpacks the bundle in it.
func unbundle(ctx context.Context, in Input) (map[string]string, error) {
	format, err := git(ctx, in.Repo, nil, "rev-parse", "--show-object-format")
	if err != nil {
		return nil, err
	}
	if _, err := git(ctx, "", nil, "init", "--quiet", "--bare", "--template=", "--initial-branch="+in.Head,
		"--object-format="+strings.TrimSpace(string(format)), in.Scratch); err != nil {
		return nil, err
	}
	bundle, err := filepath.Abs(in.Bundle)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(bundle); err != nil {
		return nil, err
	}
	out, err := git(ctx, in.Scratch, nil, "bundle", "unbundle", bundle)
	if err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		return nil, refuse(CodeBundleInvalid, "git cannot unpack the bundle, or it is not complete on its own")
	}
	refs := map[string]string{}
	for line := range strings.Lines(string(out)) {
		if oid, name, ok := strings.Cut(strings.TrimSpace(line), " "); ok {
			refs[name] = oid
		}
	}
	return refs, nil
}

// readOld reads every commit the mapped refs reach.
func (v *verifier) readOld(ctx context.Context) error {
	v.peeled = map[string]string{}
	var names []string
	var ask strings.Builder
	for _, name := range slices.Sorted(maps.Keys(v.in.Refs)) {
		if ruleOf(name) == mapped {
			names = append(names, name)
			ask.WriteString(v.in.Refs[name] + "^{commit}\n")
		}
	}
	out, err := git(ctx, v.in.Repo, strings.NewReader(ask.String()), "cat-file", "--batch-check=%(objectname) %(objecttype)")
	if err != nil {
		return err
	}
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	for i, name := range names {
		oid, kind, _ := strings.Cut(lines[i], " ")
		if kind != "commit" {
			return refuse(CodeTagInvalid, "only refs that name commits can be rewritten; delete these first", name)
		}
		v.peeled[name] = oid
	}
	v.order, v.old, err = readCommits(ctx, v.in.Repo, slices.Collect(maps.Values(v.peeled)))
	return err
}

// checkMap checks that the map covers the old history.
func (v *verifier) checkMap(context.Context) error {
	var unmapped, dropped []string
	for _, sha := range v.order {
		to, ok := v.in.Commits[sha]
		switch {
		case !ok:
			unmapped = append(unmapped, sha)
		case strings.Trim(to, "0") == "":
			dropped = append(dropped, sha)
		case to != sha:
			v.res.Commits[sha] = to
		}
	}
	switch {
	case len(dropped) > 0:
		return refuse(CodeCommitDropped, "the rewrite drops commits; run git filter-repo with --prune-empty never", dropped...)
	case len(unmapped) > 0:
		return refuse(CodeCommitUnmapped, "the commit map leaves out commits of the repo", unmapped...)
	case len(v.res.Commits) == 0:
		return refuse(CodeNothingToChange, "the rewrite changes no commit")
	}
	return nil
}

// checkNew reads the new history and checks that it has the old one's
// shape: each commit's parents are its old parents, mapped, in order. That
// also leaves no room for an added commit, since every commit the new refs
// reach is then the image of an old one.
func (v *verifier) checkNew(ctx context.Context) error {
	want := map[string]bool{}
	var ask strings.Builder
	for _, sha := range v.order {
		if to := v.in.Commits[sha]; !want[to] {
			want[to] = true
			ask.WriteString(to + "\n")
		}
	}
	out, err := git(ctx, v.in.Scratch, strings.NewReader(ask.String()), "cat-file", "--batch-check=%(objectname) %(objecttype)")
	if err != nil {
		return err
	}
	var missing []string
	for line := range strings.Lines(string(out)) {
		if oid, kind, _ := strings.Cut(strings.TrimSpace(line), " "); kind != "commit" {
			missing = append(missing, oid)
		}
	}
	if len(missing) > 0 {
		return refuse(CodeCommitMissing, "the bundle does not have commits the map names", missing...)
	}
	var tips []string
	for _, sha := range v.peeled {
		tips = append(tips, v.in.Commits[sha])
	}
	if _, v.new, err = readCommits(ctx, v.in.Scratch, tips); err != nil {
		if ctx.Err() != nil {
			return err
		}
		return refuse(CodeBundleInvalid, "the bundle leaves out part of the history")
	}
	var changed []string
	for _, sha := range v.order {
		parents := make([]string, len(v.old[sha].parents))
		for i, p := range v.old[sha].parents {
			parents[i] = v.in.Commits[p]
		}
		if !slices.Equal(parents, v.new[v.in.Commits[sha]].parents) {
			changed = append(changed, sha)
		}
	}
	if len(changed) > 0 {
		return refuse(CodeHistoryChanged, "a rewrite may change content and messages, but not reorder, drop, join or add commits", changed...)
	}
	return nil
}

// mapRefs computes the new repo's refs. The bundle's are not trusted: a
// branch or pin is its old commit, mapped, and only an annotated tag,
// which is an object of its own, comes from the bundle.
func (v *verifier) mapRefs(ctx context.Context) error {
	for name, commit := range v.peeled {
		to := v.in.Commits[commit]
		if v.in.Refs[name] == commit {
			v.res.Refs[name] = to
			continue
		}
		tag, ok := v.bundled[name]
		if !ok {
			return refuse(CodeTagInvalid, "the bundle leaves out a tag", name)
		}
		out, err := git(ctx, v.in.Scratch, strings.NewReader(tag+"\n"+tag+"^{commit}\n"), "cat-file", "--batch-check=%(objecttype) %(objectname)")
		if err != nil {
			return err
		}
		if got := strings.Fields(string(out)); len(got) != 4 || got[0] != "tag" || got[3] != to {
			return refuse(CodeTagInvalid, "a tag does not name the new id of its commit", name)
		}
		v.res.Refs[name] = tag
	}
	open := map[string]bool{}
	for _, ref := range v.in.OpenStacks {
		open[ref] = true
	}
	for name, oid := range v.in.Refs {
		switch ruleOf(name) {
		case unknown:
			v.res.Report.LeftBehind = append(v.res.Report.LeftBehind, name)
		case manifest:
			branch := stackBranch(name)
			if !open[name] {
				continue
			}
			// A stack whose tip keeps its id has kept every commit under
			// it, so its manifest holds as it is.
			if v.res.Refs[branch] != v.in.Refs[branch] {
				v.res.Report.Blocking = append(v.res.Report.Blocking, branch)
				continue
			}
			body, err := git(ctx, v.in.Repo, nil, "cat-file", "blob", oid)
			if err != nil {
				return err
			}
			if _, err := git(ctx, v.in.Scratch, bytes.NewReader(body), "hash-object", "-w", "--stdin"); err != nil {
				return err
			}
			v.res.Refs[name] = oid
		}
	}
	slices.Sort(v.res.Report.Blocking)
	slices.Sort(v.res.Report.LeftBehind)
	return nil
}

func (v *verifier) writeRefs(ctx context.Context) error {
	var batch strings.Builder
	for _, name := range slices.Sorted(maps.Keys(v.res.Refs)) {
		fmt.Fprintf(&batch, "create %s %s\n", name, v.res.Refs[name])
	}
	_, err := git(ctx, v.in.Scratch, strings.NewReader(batch.String()), "update-ref", "--stdin")
	return err
}

// fsck holds the new objects to the checks a push's are held to.
func (v *verifier) fsck(ctx context.Context) error {
	args := append(gitcmd.LocalFsckConfig(), "fsck", "--strict", "--full", "--no-dangling", "--no-progress")
	if _, err := git(ctx, v.in.Scratch, nil, args...); err != nil {
		if ctx.Err() != nil {
			return err
		}
		return refuse(CodeBundleInvalid, "the bundle does not pass git's object checks: "+firstLine(err.Error()))
	}
	return nil
}

func (v *verifier) findRemoved(ctx context.Context) error {
	var before, after []string
	for name := range v.peeled {
		before = append(before, v.in.Refs[name])
		after = append(after, v.res.Refs[name])
	}
	old, err := objects(ctx, v.in.Repo, before)
	if err != nil {
		return err
	}
	kept, err := objects(ctx, v.in.Scratch, after)
	if err != nil {
		return err
	}
	maps.DeleteFunc(old, func(oid string, _ bool) bool { return kept[oid] })
	v.res.Removed = old
	ids := slices.Sorted(maps.Keys(old))
	out, err := git(ctx, v.in.Repo, strings.NewReader(strings.Join(ids, "\n")+"\n"), "cat-file", "--batch-check=%(objectname) %(objecttype) %(objectsize)")
	if err != nil {
		return err
	}
	for line := range strings.Lines(string(out)) {
		if f := strings.Fields(line); len(f) == 3 && f[1] == "blob" && f[2] != "0" {
			v.res.RemovedBlobs = append(v.res.RemovedBlobs, f[0])
		}
	}
	return nil
}

func (v *verifier) report(ctx context.Context) error {
	r := &v.res.Report
	r.Commits, r.Rewritten = len(v.order), len(v.res.Commits)
	pairs := map[[2]string]int{}
	for _, sha := range v.order {
		to, ok := v.res.Commits[sha]
		if !ok {
			continue
		}
		if r.FirstRewritten == "" {
			r.FirstRewritten = sha
		}
		o, n := v.old[sha], v.new[to]
		if o.tree != n.tree {
			pairs[[2]string{o.tree, n.tree}]++
		}
		if o.author != n.author || o.committer != n.committer {
			r.Authors++
		}
		if o.dates != n.dates {
			r.Dates++
		}
		if o.message != n.message {
			r.Messages++
		}
		if o.signed && !n.signed {
			r.Unsigned++
		}
	}
	files, err := changedFiles(ctx, v.in, pairs)
	if err != nil {
		return err
	}
	for path, n := range files {
		r.Files = append(r.Files, ChangedFile{Path: path, Commits: n})
	}
	slices.SortFunc(r.Files, func(a, b ChangedFile) int {
		if a.Commits != b.Commits {
			return b.Commits - a.Commits
		}
		return strings.Compare(a.Path, b.Path)
	})
	r.FileCount = len(r.Files)
	r.Files = r.Files[:min(len(r.Files), maxReportFiles)]
	for _, name := range slices.Sorted(maps.Keys(v.peeled)) {
		if strings.HasPrefix(name, "refs/gitstack/") || v.res.Refs[name] == v.in.Refs[name] {
			continue
		}
		sha := v.peeled[name]
		r.Refs = append(r.Refs, MovedRef{Name: name, Old: v.in.Refs[name], New: v.res.Refs[name],
			SameFiles: v.old[sha].tree == v.new[v.in.Commits[sha]].tree})
	}
	return nil
}
