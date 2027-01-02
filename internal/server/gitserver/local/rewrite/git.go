package rewrite

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
)

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}

// git runs one git command and returns what it printed.
func git(ctx context.Context, dir string, in io.Reader, args ...string) ([]byte, error) {
	return gitEnv(ctx, dir, nil, in, args...)
}

func gitEnv(ctx context.Context, dir string, env []string, in io.Reader, args ...string) ([]byte, error) {
	var out, errb bytes.Buffer
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: dir, Env: env}, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, &out, &errb
	if err := cmd.Run(); err != nil {
		sub, _ := gitcmd.Subcommand(args)
		return nil, fmt.Errorf("%s (git %s: %w)", strings.TrimSpace(errb.String()), sub, err)
	}
	return out.Bytes(), nil
}

// stream runs one git command and hands its output to read as it comes.
func stream(ctx context.Context, dir string, env []string, in io.Reader, read func(*bufio.Reader) error, args ...string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var errb bytes.Buffer
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: dir, Env: env}, args...)
	cmd.Stdin, cmd.Stderr = in, &errb
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	rerr := read(bufio.NewReaderSize(out, 1<<16))
	if rerr != nil {
		cancel()
	}
	werr := cmd.Wait()
	if rerr != nil {
		return rerr
	}
	if werr != nil {
		sub, _ := gitcmd.Subcommand(args)
		return fmt.Errorf("%s (git %s: %w)", strings.TrimSpace(errb.String()), sub, werr)
	}
	return nil
}

// commit is what a rewrite may and may not change of a commit.
type commit struct {
	tree              string
	parents           []string
	author, committer string // name and address
	dates             string // both, with their zones
	signed            bool
	message           [sha256.Size]byte
}

// readCommits reads every commit tips reach, and lists them with parents
// before children.
func readCommits(ctx context.Context, dir string, tips []string) ([]string, map[string]commit, error) {
	list, err := git(ctx, dir, strings.NewReader(strings.Join(tips, "\n")+"\n"), "rev-list", "--topo-order", "--reverse", "--stdin")
	if err != nil {
		return nil, nil, err
	}
	order := strings.Fields(string(list))
	commits := make(map[string]commit, len(order))
	err = stream(ctx, dir, nil, bytes.NewReader(list), func(r *bufio.Reader) error {
		for _, sha := range order {
			head, err := r.ReadString('\n')
			if err != nil {
				return fmt.Errorf("read commit %s: %w", sha, err)
			}
			f := strings.Fields(head)
			if len(f) != 3 || f[0] != sha || f[1] != "commit" {
				return fmt.Errorf("read commit %s: git answered %q", sha, strings.TrimSpace(head))
			}
			size, err := strconv.Atoi(f[2])
			if err != nil {
				return fmt.Errorf("read commit %s: %w", sha, err)
			}
			body := make([]byte, size+1)
			if _, err := io.ReadFull(r, body); err != nil {
				return fmt.Errorf("read commit %s: %w", sha, err)
			}
			commits[sha] = parseCommit(body[:size])
		}
		return nil
	}, "cat-file", "--batch", "--buffer")
	return order, commits, err
}

func parseCommit(body []byte) commit {
	var c commit
	head, message, _ := bytes.Cut(body, []byte("\n\n"))
	c.message = sha256.Sum256(message)
	for line := range strings.Lines(string(head)) {
		key, val, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		switch key {
		case "tree":
			c.tree = val
		case "parent":
			c.parents = append(c.parents, val)
		case "author", "committer":
			who, when := val, ""
			if i := strings.LastIndexByte(val, '>'); i >= 0 {
				who, when = val[:i+1], val[i+1:]
			}
			if key == "author" {
				c.author = who
			} else {
				c.committer = who
			}
			c.dates += when
		case "gpgsig", "gpgsig-sha256":
			c.signed = true
		}
	}
	return c
}

// objects gives each every object roots reach, themselves included, with a
// path it has there, "" for a commit. The strings hold only during the call.
func objects(ctx context.Context, dir string, roots []string, each func(oid, path string)) error {
	return stream(ctx, dir, nil, strings.NewReader(strings.Join(roots, "\n")+"\n"), func(r *bufio.Reader) error {
		sc := bufio.NewScanner(r)
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			oid, path, _ := strings.Cut(sc.Text(), " ")
			each(oid, path)
		}
		return sc.Err()
	}, "rev-list", "--objects", "--stdin")
}

// both is the environment in which the scratch repo's git also sees the
// old repo's objects, to compare the two.
func both(in Input) []string {
	return []string{gitcmd.AlternatesEnv(filepath.Join(in.Repo, "objects"))}
}

// changes is how many commits something differs in, and the newest of them
// with its place in their order.
type changes struct {
	commits, at int
	newest      string
}

// changedFiles finds, for each path that differs in some pair of old and
// new trees, the commits it differs in. pairs has each pair's commits.
func changedFiles(ctx context.Context, in Input, pairs map[[2]string]changes) (map[string]changes, error) {
	out := map[string]changes{}
	if len(pairs) == 0 {
		return out, nil
	}
	var ask strings.Builder
	for p := range pairs {
		ask.WriteString(p[0] + " " + p[1] + "\n")
	}
	// Each pair's files follow a line with the pair. With --raw -z a file
	// is ":<modes, ids, status>" NUL "<path>" NUL, so the first byte tells
	// a file from the next pair whatever the path holds.
	err := stream(ctx, in.Scratch, both(in), strings.NewReader(ask.String()), func(r *bufio.Reader) error {
		var c changes
		for {
			b, err := r.Peek(1)
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			if b[0] != ':' {
				line, err := r.ReadString('\n')
				if err != nil {
					return err
				}
				a, b, _ := strings.Cut(strings.TrimSpace(line), " ")
				n, ok := pairs[[2]string{a, b}]
				if !ok {
					return fmt.Errorf("git diff-tree answered %q", strings.TrimSpace(line))
				}
				c = n
				continue
			}
			if _, err := r.ReadString(0); err != nil {
				return err
			}
			path, err := r.ReadString(0)
			if err != nil {
				return err
			}
			path = strings.TrimSuffix(path, "\x00")
			had := out[path]
			if had.commits == 0 || c.at > had.at {
				had.at, had.newest = c.at, c.newest
			}
			had.commits += c.commits
			out[path] = had
		}
	}, "diff-tree", "--stdin", "-r", "-z", "--raw", "--no-renames")
	return out, err
}

// Range is the commits a patchset covers: after Base, through Tip.
type Range struct{ Base, Tip string }

// ChangedDiffs reports, for each range of old commits, whether its diff
// reads differently once its commits are replaced.
func (r *Result) ChangedDiffs(ctx context.Context, ranges []Range) ([]bool, error) {
	to := func(sha string) string {
		if n, ok := r.Commits[sha]; ok {
			return n
		}
		return sha
	}
	out := make([]bool, len(ranges))
	var before, after []Range
	var at []int
	for i, rg := range ranges {
		if n := (Range{to(rg.Base), to(rg.Tip)}); n != rg {
			before, after, at = append(before, rg), append(after, n), append(at, i)
		}
	}
	old, err := diffSums(ctx, r.in, before)
	if err != nil {
		return nil, err
	}
	now, err := diffSums(ctx, r.in, after)
	if err != nil {
		return nil, err
	}
	for j, i := range at {
		out[i] = old[j] != now[j]
	}
	return out, nil
}

// diffSums is a digest of each range's patch, without the file ids git
// prints in it.
func diffSums(ctx context.Context, in Input, ranges []Range) ([][sha256.Size]byte, error) {
	out := make([][sha256.Size]byte, len(ranges))
	if len(ranges) == 0 {
		return out, nil
	}
	var ask, trees strings.Builder
	for _, rg := range ranges {
		trees.WriteString(rg.Base + "^{tree}\n" + rg.Tip + "^{tree}\n")
	}
	list, err := gitEnv(ctx, in.Scratch, both(in), strings.NewReader(trees.String()), "cat-file", "--batch-check=%(objectname)")
	if err != nil {
		return nil, err
	}
	ids := strings.Split(strings.TrimRight(string(list), "\n"), "\n")
	if len(ids) != 2*len(ranges) {
		return nil, fmt.Errorf("git cat-file answered %d of %d trees", len(ids), 2*len(ranges))
	}
	heads := make([]string, len(ranges))
	for i := range ranges {
		heads[i] = ids[2*i] + " " + ids[2*i+1]
		ask.WriteString(heads[i] + "\n")
	}
	// Every line of a patch has a prefix or is one of git's own headers,
	// so a line that is exactly the next pair starts that pair's patch.
	err = stream(ctx, in.Scratch, both(in), strings.NewReader(ask.String()), func(r *bufio.Reader) error {
		i, h := -1, sha256.New()
		done := func() {
			if i >= 0 {
				out[i] = [sha256.Size]byte(h.Sum(nil))
			}
			h.Reset()
		}
		for {
			line, err := r.ReadBytes('\n')
			if len(line) > 0 {
				switch {
				case i+1 < len(heads) && string(bytes.TrimSuffix(line, []byte("\n"))) == heads[i+1]:
					done()
					i++
				case !bytes.HasPrefix(line, []byte("index ")):
					h.Write(line)
				}
			}
			if errors.Is(err, io.EOF) {
				done()
				if i != len(heads)-1 {
					return fmt.Errorf("git diff-tree answered %d of %d pairs", i+1, len(heads))
				}
				return nil
			}
			if err != nil {
				return err
			}
		}
	}, "diff-tree", "--stdin", "-r", "-p", "--binary", "--no-renames", "--no-color", "--no-ext-diff", "--no-textconv")
	return out, err
}
