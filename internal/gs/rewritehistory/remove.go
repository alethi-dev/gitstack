package rewritehistory

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
)

// Removal is what Remove takes out of a history: texts, and files or
// folders by their path from the repo's root.
type Removal struct {
	Texts []Text
	Paths []string
}

// CleanPaths checks the paths a person named.
func CleanPaths(paths []string) ([]string, error) {
	var out []string
	for _, p := range paths {
		clean := strings.TrimSuffix(strings.TrimPrefix(p, "./"), "/")
		if !fs.ValidPath(clean) || clean == "." {
			return nil, &clierr.Error{Code: "path_invalid", Msg: fmt.Sprintf("%q is not a path in the repo", p), Hint: "write it from the repo's root, such as docs/partners.md"}
		}
		if !slices.Contains(out, clean) {
			out = append(out, clean)
		}
	}
	return out, nil
}

// Found is where one item of a Removal was.
type Found struct {
	// Line is a text's place in its file, and Path a path to remove.
	Line int
	Path string
	// Files are the files with the text, by one path each.
	Files []string
	// Commits counts the commits with it, First is the oldest, and Tags
	// counts the tags whose message has it.
	Commits, Tags int
	First         string
	// Reviews are the reviews with a patchset that has it.
	Reviews []string
}

// Nowhere reports whether the item was not found.
func (f Found) Nowhere() bool { return f.Commits+f.Tags == 0 }

// Result is what Remove did to a clone.
type Result struct {
	Commits, Rewritten int
	// Found has the texts, in order, then the paths.
	Found []Found
	// Names are the branches and tags with a text in their name, which a
	// rewrite cannot change.
	Names []string
}

// set is a set of the items of a Removal.
type set []uint64

func (s set) add(i int) { s[i/64] |= 1 << (i % 64) }
func (s set) has(i int) bool {
	return s != nil && s[i/64]&(1<<(i%64)) != 0
}
func (s set) join(o set) {
	for i := range o {
		s[i] |= o[i]
	}
}
func (s set) empty() bool {
	return !slices.ContainsFunc(s, func(w uint64) bool { return w != 0 })
}

// remover rewrites one clone. An object without anything to remove, in
// itself or under it, keeps its id: so do the commits from before the first
// one that changes, with their signatures.
type remover struct {
	what  Removal
	pack  *packWriter
	trees *objectReader

	blobs   map[string]string // the new id of each file that changes
	blobHas map[string]set
	binary  map[string]bool // files with a text that are not text
	folders map[string]folder
	named   map[string]set // the texts in a file name

	old       []string          // every commit's id, sorted
	commits   map[string]string // every commit's new id
	commitHas map[string]set
	tags      map[string]string
	pairs     map[[2]string]bool // the old and new root folders that differ
	stuck     map[stuck]bool
	res       *Result
}

// folder is what became of one.
type folder struct {
	id    string
	has   set
	stuck []stuck
}

// stuck is a text that cannot be taken out where it is.
type stuck struct {
	path string
	line int
	name bool // it is in the file's name
}

// cut is a path to remove, from the folder at hand.
type cut struct {
	item int
	path string
}

const emptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

// Remove takes what out of every commit of the clone at dir, which Prepare
// made, and leaves the commit map Submit sends. It changes the clone's refs
// only once the new history is complete and holds what the old one did,
// less what was to be removed.
func Remove(ctx context.Context, dir string, what Removal) (_ *Result, err error) {
	if _, err := Load(dir); err != nil {
		return nil, err
	}
	if err := checkReplacements(what.Texts); err != nil {
		return nil, err
	}
	refs, err := history(ctx, dir)
	if err != nil {
		return nil, err
	}
	r := &remover{what: what, blobs: map[string]string{}, blobHas: map[string]set{}, binary: map[string]bool{}, folders: map[string]folder{},
		named: map[string]set{}, commits: map[string]string{}, commitHas: map[string]set{}, tags: map[string]string{},
		pairs: map[[2]string]bool{}, stuck: map[stuck]bool{}, res: &Result{}}
	for _, t := range what.Texts {
		r.res.Found = append(r.res.Found, Found{Line: t.Line})
	}
	for _, p := range what.Paths {
		r.res.Found = append(r.res.Found, Found{Path: p})
	}
	if r.pack, err = newPackWriter(dir); err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, r.pack.close()) }()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if r.trees, err = newObjectReader(ctx, dir); err != nil {
		return nil, err
	}
	defer r.trees.close()

	if err := r.files(ctx, dir, refs); err != nil {
		return nil, err
	}
	if err := r.history(ctx, dir, refs); err != nil {
		return nil, err
	}
	moved, err := r.refs(ctx, dir, refs)
	if err != nil {
		return nil, err
	}
	if len(r.stuck) > 0 {
		return r.res, stuckError(slices.Collect(maps.Keys(r.stuck)))
	}
	if r.res.Rewritten == 0 && moved == "" {
		return r.res, nil
	}
	if err := r.pack.store(ctx, dir); err != nil {
		return nil, err
	}
	if err := r.prove(ctx, dir); err != nil {
		return nil, err
	}
	if err := r.writeMap(dir); err != nil {
		return nil, err
	}
	return r.res, run(ctx, dir, strings.NewReader(moved), os.Stderr, "update-ref", "--stdin")
}

// checkReplacements refuses a replacement that would put a text back.
func checkReplacements(texts []Text) error {
	for _, t := range texts {
		for _, other := range texts {
			if other.re.Match(t.with) {
				return &clierr.Error{Code: "replacement_has_text", Msg: fmt.Sprintf("what line %d puts in is found by line %d, so the text would still be there", t.Line, other.Line),
					Hint: fmt.Sprintf("give line %d another replacement: text==>replacement", t.Line)}
			}
		}
	}
	return nil
}

func (r *remover) items() set { return make(set, len(r.res.Found)/64+1) }

// replace takes the texts out of body. Where two of them overlap, all of
// both goes and the longer one's replacement stands there, so no part of a
// text is left because a shorter one was found in it first.
func (r *remover) replace(body []byte) ([]byte, set) {
	var has set
	// Taking one out can join what was around it into another.
	for range 10 {
		type span struct {
			from, to, size int
			with           []byte
		}
		var spans []span
		for i, t := range r.what.Texts {
			for _, at := range t.re.FindAllIndex(body, -1) {
				if at[0] == at[1] {
					continue
				}
				if has == nil {
					has = r.items()
				}
				has.add(i)
				spans = append(spans, span{at[0], at[1], at[1] - at[0], t.with})
			}
		}
		if len(spans) == 0 {
			break
		}
		slices.SortStableFunc(spans, func(a, b span) int { return cmp.Compare(a.from, b.from) })
		joined := spans[:1]
		for _, s := range spans[1:] {
			last := &joined[len(joined)-1]
			if s.from >= last.to {
				joined = append(joined, s)
				continue
			}
			if s.size > last.size {
				last.size, last.with = s.size, s.with
			}
			last.to = max(last.to, s.to)
		}
		out, at := make([]byte, 0, len(body)), 0
		for _, s := range joined {
			out = append(append(out, body[at:s.from]...), s.with...)
			at = s.to
		}
		body = append(out, body[at:]...)
	}
	return body, has
}

// files looks for the texts in every version of every file.
func (r *remover) files(ctx context.Context, dir string, refs map[string]string) error {
	if len(r.what.Texts) == 0 {
		return nil
	}
	ids, paths, err := reachable(ctx, dir, refs)
	if err != nil {
		return err
	}
	seen := make([]map[string]bool, len(r.what.Texts))
	err = eachObject(ctx, dir, ids, func(id, kind string, body []byte) error {
		if kind != "blob" {
			return nil
		}
		now, has := r.replace(body)
		for _, text := range wide(body) {
			if _, in := r.replace(text); in != nil {
				if has == nil {
					has = r.items()
				}
				has.join(in)
				r.binary[id] = true
			}
		}
		if has == nil {
			return nil
		}
		r.blobHas[id] = has
		for i := range r.what.Texts {
			if has.has(i) {
				if seen[i] == nil {
					seen[i] = map[string]bool{}
				}
				seen[i][paths[id]] = true
			}
		}
		// A replacement would break a file that is not text.
		if r.binary[id] = r.binary[id] || notText(body); r.binary[id] {
			return nil
		}
		r.blobs[id], err = r.pack.add("blob", now)
		return err
	})
	for i, paths := range seen {
		r.res.Found[i].Files = slices.Sorted(maps.Keys(paths))
	}
	return err
}

// folder rewrites the folder id, with cuts to remove in it.
func (r *remover) folder(id string, cuts []cut) (folder, error) {
	key := id
	for _, c := range cuts {
		key += "\x00" + strconv.Itoa(c.item) + " " + c.path
	}
	if f, ok := r.folders[key]; ok {
		return f, nil
	}
	body, err := r.trees.read(id, "tree")
	if err != nil {
		return folder{}, err
	}
	out := folder{id: id, has: r.items()}
	entries := parseTree(body)
	kept := make([]treeEntry, 0, len(entries))
	for _, e := range entries {
		var under []cut
		gone := false
		for _, c := range cuts {
			first, rest, more := strings.Cut(c.path, "/")
			switch {
			case first != e.name:
			case more:
				under = append(under, cut{c.item, rest})
			default:
				gone = true
				out.has.add(c.item)
			}
		}
		if gone {
			under = nil
		}
		var in folder
		switch e.mode {
		case modeSubmodule:
		case modeFolder:
			if in, err = r.folder(e.id, under); err != nil {
				return folder{}, err
			}
		default:
			in = folder{id: cmp.Or(r.blobs[e.id], e.id), has: r.blobHas[e.id]}
			for i, t := range r.what.Texts {
				if r.binary[e.id] && in.has.has(i) {
					in.stuck = append(in.stuck, stuck{line: t.Line})
				}
			}
		}
		out.has.join(in.has)
		names := r.inName(e.name)
		out.has.join(names)
		if gone {
			continue
		}
		for i, t := range r.what.Texts {
			if names.has(i) {
				out.stuck = append(out.stuck, stuck{path: e.name, line: t.Line, name: true})
			}
		}
		for _, s := range in.stuck {
			s.path = strings.TrimSuffix(e.name+"/"+s.path, "/")
			out.stuck = append(out.stuck, s)
		}
		// git has no empty folders, so one goes with its last file.
		if e.mode == modeFolder && in.id == emptyTree && e.id != emptyTree {
			continue
		}
		if in.id != "" {
			e.id = in.id
		}
		kept = append(kept, e)
	}
	if !slices.Equal(kept, entries) {
		now, err := formatTree(kept)
		if err != nil {
			return folder{}, err
		}
		if out.id, err = r.pack.add("tree", now); err != nil {
			return folder{}, err
		}
	}
	r.folders[key] = out
	return out, nil
}

func (r *remover) inName(name string) set {
	has, ok := r.named[name]
	if !ok {
		_, has = r.replace([]byte(name))
		r.named[name] = has
	}
	return has
}

// history rewrites the commits, each after its parents.
func (r *remover) history(ctx context.Context, dir string, refs map[string]string) error {
	var list bytes.Buffer
	if err := runTo(ctx, dir, names(refs), &list, os.Stderr, "rev-list", "--topo-order", "--reverse", "--stdin"); err != nil {
		return err
	}
	order := strings.Fields(list.String())
	r.old = slices.Sorted(slices.Values(order))
	r.res.Commits = len(order)
	return eachObject(ctx, dir, order, func(id, _ string, body []byte) error {
		now, has, err := r.commit(id, body)
		if err != nil {
			return err
		}
		r.commits[id] = now
		if now != id {
			r.res.Rewritten++
		}
		if has.empty() {
			return nil
		}
		r.commitHas[id] = has
		for i := range r.res.Found {
			if f := &r.res.Found[i]; has.has(i) {
				f.Commits++
				f.First = cmp.Or(f.First, id)
			}
		}
		return nil
	})
}

func (r *remover) commit(id string, body []byte) (string, set, error) {
	heads, message := parseHeaders(body)
	has := r.items()
	changed := false
	out := make([]header, 0, len(heads))
	for _, h := range heads {
		was := h.value
		switch h.key {
		case "tree":
			cuts := make([]cut, len(r.what.Paths))
			for i, p := range r.what.Paths {
				cuts[i] = cut{len(r.what.Texts) + i, p}
			}
			root, err := r.folder(h.value, cuts)
			if err != nil {
				return "", nil, err
			}
			has.join(root.has)
			for _, s := range root.stuck {
				r.stuck[s] = true
			}
			if h.value = root.id; h.value != was {
				r.pairs[[2]string{was, h.value}] = true
			}
		case "parent":
			var ok bool
			if h.value, ok = r.commits[h.value]; !ok {
				return "", nil, fmt.Errorf("commit %s comes before its parent %s", id, was)
			}
		default:
			var hit set
			if h.value, hit = r.header(h.key, h.value); hit != nil {
				has.join(hit)
				changed = true
			}
		}
		changed = changed || h.value != was
		if h.value != "" || was == "" {
			out = append(out, h)
		}
	}
	now, hit := r.replace(message)
	has.join(hit)
	if !changed && hit == nil {
		return id, has, nil
	}
	// A signature is of the commit as it was, and a mergetag of a parent.
	out = slices.DeleteFunc(out, func(h header) bool { return strings.HasPrefix(h.key, "gpgsig") || h.key == "mergetag" })
	next, err := r.pack.add("commit", formatHeaders(out, r.renumber(now)))
	return next, has, err
}

// header takes the texts out of a header a person's words can be in; one
// that is no person's comes back empty, to be left out.
func (r *remover) header(key, value string) (string, set) {
	switch key {
	case "author", "committer", "tagger":
		return r.person(value)
	case "encoding", "gpgsig", "gpgsig-sha256", "object", "type", "tag":
		return value, nil
	}
	if _, has := r.replace([]byte(value)); has != nil {
		return "", has
	}
	return value, nil
}

// person takes the texts out of a name and an email, and keeps them a name
// and an email.
func (r *remover) person(value string) (string, set) {
	who, when := cutPerson(value)
	_, whole := r.replace([]byte(who))
	if whole == nil {
		return value, nil
	}
	name, email, _ := strings.Cut(strings.TrimSuffix(who, ">"), "<")
	part := func(s string) string {
		out, _ := r.replace([]byte(s))
		return strings.TrimSpace(strings.Map(func(c rune) rune {
			if strings.ContainsRune("<>\n\x00", c) {
				return -1
			}
			return c
		}, string(out)))
	}
	name, email = cmp.Or(part(name), "removed"), part(email)
	if _, left := r.replace([]byte(name + " <" + email + ">")); left != nil {
		name, email = "removed", "removed"
	}
	return name + " <" + email + ">" + when, whole
}

var commitID = regexp.MustCompile(`\b[0-9a-f]{7,40}\b`)

// renumber gives a message the new ids of the commits it names.
func (r *remover) renumber(message []byte) []byte {
	return commitID.ReplaceAllFunc(message, func(b []byte) []byte {
		short := string(b)
		i, _ := slices.BinarySearch(r.old, short)
		if i == len(r.old) || !strings.HasPrefix(r.old[i], short) || i+1 < len(r.old) && strings.HasPrefix(r.old[i+1], short) {
			return b
		}
		// One not rewritten yet is on another branch, and keeps its old id,
		// which GitStack follows.
		if now := r.commits[r.old[i]]; now != "" {
			return []byte(now[:len(short)])
		}
		return b
	})
}

// refs computes where each ref goes, as git update-ref reads it, and which
// reviews had what.
func (r *remover) refs(ctx context.Context, dir string, refs map[string]string) (string, error) {
	var moved strings.Builder
	reviews := make([]map[string]bool, len(r.res.Found))
	for _, name := range slices.Sorted(maps.Keys(refs)) {
		at := refs[name]
		now, ok := r.commits[at]
		if !ok {
			var err error
			if now, err = r.tag(ctx, dir, name, at); err != nil {
				return "", err
			}
		}
		if now != at {
			fmt.Fprintf(&moved, "update %s %s %s\n", name, now, at)
		}
		if review, ok := strings.CutPrefix(name, "refs/gitstack/reviews/"); ok {
			review, _, _ = strings.Cut(review, "/")
			for i := range reviews {
				if r.commitHas[at].has(i) {
					if reviews[i] == nil {
						reviews[i] = map[string]bool{}
					}
					reviews[i][review] = true
				}
			}
		} else if short := shortRef(name); r.inName(short) != nil {
			r.res.Names = append(r.res.Names, short)
		}
	}
	for i, ids := range reviews {
		r.res.Found[i].Reviews = slices.SortedFunc(maps.Keys(ids), func(a, b string) int {
			return cmp.Or(len(a)-len(b), strings.Compare(a, b))
		})
	}
	return moved.String(), nil
}

// shortRef is a branch or tag as a person names it.
func shortRef(name string) string {
	for _, kind := range []string{"refs/heads/", "refs/tags/", "refs/"} {
		if short, ok := strings.CutPrefix(name, kind); ok {
			return short
		}
	}
	return name
}

// signatures start the signature at the end of a tag's message.
var signatures = regexp.MustCompile(`(?m)^-----BEGIN (PGP|SSH|SIGNED) (SIGNATURE|MESSAGE)-----$`)

// tag rewrites the annotated tag id, which name points at.
func (r *remover) tag(ctx context.Context, dir, name, id string) (string, error) {
	if now, ok := r.tags[id]; ok {
		return now, nil
	}
	var now string
	return now, eachObject(ctx, dir, []string{id}, func(_, kind string, body []byte) error {
		if kind != "tag" {
			return &clierr.Error{Code: "tag_invalid", Msg: name + " names a " + map[string]string{"blob": "file", "tree": "folder"}[kind] + ", not a commit, and cannot be rewritten",
				Hint: "delete it first: gs tag -d " + strings.TrimPrefix(name, "refs/tags/")}
		}
		heads, message := parseHeaders(body)
		changed := false
		has := r.items()
		for i, h := range heads {
			var hit set
			if h.key == "object" {
				var ok bool
				if heads[i].value, ok = r.commits[h.value]; !ok {
					var err error
					if heads[i].value, err = r.tag(ctx, dir, name, h.value); err != nil {
						return err
					}
				}
			} else if heads[i].value, hit = r.header(h.key, h.value); hit != nil {
				has.join(hit)
			}
			changed = changed || heads[i].value != h.value
		}
		text, hit := r.replace(message)
		has.join(hit)
		for i := range r.res.Found {
			if has.has(i) {
				r.res.Found[i].Tags++
			}
		}
		now = id
		if changed || hit != nil {
			if at := signatures.FindIndex(text); at != nil {
				text = text[:at[0]]
			}
			heads = slices.DeleteFunc(heads, func(h header) bool { return h.value == "" || strings.HasPrefix(h.key, "gpgsig") })
			var err error
			if now, err = r.pack.add("tag", formatHeaders(heads, r.renumber(text))); err != nil {
				return err
			}
		}
		r.tags[id] = now
		return nil
	})
}

// prove has git compare every folder that changed with what it was: a file
// may be gone where it was to go, or be the same file without the texts,
// and nothing else may differ.
func (r *remover) prove(ctx context.Context, dir string) error {
	if len(r.pairs) == 0 {
		return nil
	}
	var ask strings.Builder
	for p := range r.pairs {
		ask.WriteString(p[0] + " " + p[1] + "\n")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "--no-replace-objects", "diff-tree", "--stdin", "-r", "-z", "--raw", "--no-renames", "--no-abbrev")
	cmd.Dir, cmd.Stdin, cmd.Stderr = dir, strings.NewReader(ask.String()), os.Stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return gitErr("diff-tree", err)
	}
	if err := r.proveFiles(bufio.NewReader(pipe)); err != nil {
		cancel()
		_ = cmd.Wait()
		return err
	}
	return gitDone("diff-tree", cmd.Wait())
}

func (r *remover) proveFiles(in *bufio.Reader) error {
	// A pair's files follow a line with the pair; a file is
	// ":<modes, ids, status>" NUL "<path>" NUL.
	for {
		b, err := in.Peek(1)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if b[0] != ':' {
			if _, err := in.ReadString('\n'); err != nil {
				return err
			}
			continue
		}
		what, err := in.ReadString(0)
		if err != nil {
			return err
		}
		path, err := in.ReadString(0)
		if err != nil {
			return err
		}
		path = strings.TrimSuffix(path, "\x00")
		f := strings.Fields(strings.Trim(what, ":\x00"))
		if len(f) != 5 {
			return fmt.Errorf("git diff-tree: %q", what)
		}
		switch {
		case f[4] == "D" && slices.ContainsFunc(r.what.Paths, func(p string) bool { return path == p || strings.HasPrefix(path, p+"/") }):
		case f[4] == "M" && f[0] == f[1] && r.blobs[f[2]] == f[3]:
		default:
			return &clierr.Error{Code: "rewrite_unsafe", Msg: fmt.Sprintf("the new history differs in %s, which was not to change; this is a bug in gs, and nothing was uploaded", path)}
		}
	}
}

func (r *remover) writeMap(dir string) error {
	var out strings.Builder
	out.WriteString("old new\n")
	for _, id := range r.old {
		out.WriteString(id + " " + r.commits[id] + "\n")
	}
	at := filepath.Join(dir, commitMapFile)
	if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
		return err
	}
	return os.WriteFile(at, []byte(out.String()), 0o600)
}

// stuckError says where a text is that only removing the file takes out.
func stuckError(at []stuck) error {
	slices.SortFunc(at, func(a, b stuck) int { return cmp.Or(strings.Compare(a.path, b.path), a.line-b.line) })
	var lines, paths []string
	for _, s := range at {
		where := "inside " + s.path + ", which is not a text file"
		if s.name {
			where = "in the name of " + s.path
		}
		lines = append(lines, fmt.Sprintf("line %d is %s", s.line, where))
		if !slices.Contains(paths, "--path "+strconv.Quote(s.path)) {
			paths = append(paths, "--path "+strconv.Quote(s.path))
		}
	}
	const most = 5
	msg := strings.Join(lines[:min(len(lines), most)], "; ")
	if n := len(lines) - most; n > 0 {
		msg += fmt.Sprintf("; and %d more", n)
	}
	return &clierr.Error{Code: "text_stuck", Msg: "gs cannot take a text out of there: " + msg,
		Hint: "add " + strings.Join(paths[:min(len(paths), most)], " ") + " to remove the whole file or folder, or leave that line out"}
}
