// Package policygit reads a change's facts for a policy script
// (policyscript.Change) from git: the files a range changes with their
// stats and diffs, the stack's files, and the commits. It runs git, so the
// git side and the gs CLI use it; app code gets the facts through a
// gitserver operation.
package policygit

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/policyscript"
)

// Build reads the change from base to tip in the repository at gitDir:
// the files and diffs of base..tip, the files of stackBase..tip, and the
// commits of base..tip, oldest first. A stackBase of "" or base makes the
// stack's files the slice's own. Revisions may be commit ids or any
// revision git resolves, but never start with "-".
func Build(ctx context.Context, gitDir, base, tip, stackBase string) (policyscript.Change, error) {
	for _, r := range []string{base, tip, stackBase} {
		if strings.HasPrefix(r, "-") {
			return policyscript.Change{}, fmt.Errorf("policy facts: revision %q starts with -", r)
		}
	}
	if base == "" || tip == "" {
		return policyscript.Change{}, errors.New("policy facts: base and tip are required")
	}
	var c policyscript.Change
	var err error
	var patches []int
	if c.Files, patches, err = files(ctx, gitDir, base, tip); err != nil {
		return policyscript.Change{}, err
	}
	if c.Diffs, c.DiffOverCap, err = diffs(ctx, gitDir, base, tip, c.Files, patches); err != nil {
		return policyscript.Change{}, err
	}
	if stackBase == "" || stackBase == base {
		c.StackFiles = append([]policyscript.File(nil), c.Files...)
	} else if c.StackFiles, err = Files(ctx, gitDir, stackBase, tip); err != nil {
		return policyscript.Change{}, err
	}
	if c.Commits, err = commits(ctx, gitDir, base, tip); err != nil {
		return policyscript.Change{}, err
	}
	return c, nil
}

// diffFlags keep a repo's own config from changing what a diff prints: no
// external diff or textconv driver, no colors, no path relative to a
// subdirectory, no order file, renames found the same way every time.
var diffFlags = []string{"--no-ext-diff", "--no-textconv", "--no-color", "--no-relative", "-M", "-O" + os.DevNull}

// Files lists the files base..tip changes, in git's path order, with
// renames found. Each carries its line counts and its size at tip.
func Files(ctx context.Context, gitDir, base, tip string) ([]policyscript.File, error) {
	fs, _, err := files(ctx, gitDir, base, tip)
	return fs, err
}

// files is Files, also returning how many patches `git diff -p` prints
// for each file: two for a typechange (a deletion, then a creation), one
// otherwise.
func files(ctx context.Context, gitDir, base, tip string) ([]policyscript.File, []int, error) {
	args := append([]string{"diff"}, diffFlags...)
	args = append(args, "--raw", "--numstat", "--no-abbrev", "-z", "--end-of-options", base, tip, "--")
	out, err := output(ctx, gitDir, nil, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("policy facts: diff %s..%s: %w", base, tip, err)
	}
	fs, blobs, patches, err := parseRawNumstat(out)
	if err != nil {
		return nil, nil, fmt.Errorf("policy facts: diff %s..%s: %w", base, tip, err)
	}
	sizes, err := blobSizes(ctx, gitDir, blobs)
	if err != nil {
		return nil, nil, err
	}
	for i := range fs {
		if blobs[i] != "" {
			fs[i].Size = sizes[blobs[i]]
		}
	}
	return fs, patches, nil
}

// parseRawNumstat parses `git diff --raw --numstat -z`: every file's raw
// record, then every file's numstat record, in the same order. It returns
// the files and, for each, the blob id at the tip ("" for a deleted file
// or a submodule, which have no blob there) and the number of patches
// `git diff -p` prints for it: a typechange (T: between a file, a symlink
// and a submodule) is one record here but a deletion patch and a creation
// patch there.
func parseRawNumstat(out []byte) ([]policyscript.File, []string, []int, error) {
	f := gitcmd.SplitZ(out)
	var files []policyscript.File
	var blobs []string
	var patches []int
	i := 0
	// A raw record is ":<old mode> <new mode> <old id> <new id> <status>",
	// then one path, or the old and new paths of a rename or copy. A
	// numstat record starts with a count or "-", never ":".
	for i < len(f) && strings.HasPrefix(f[i], ":") {
		head := strings.Fields(f[i][1:])
		if len(head) != 5 || head[4] == "" {
			return nil, nil, nil, fmt.Errorf("raw record %q", f[i])
		}
		code := head[4][0]
		paths := 1
		if code == 'R' || code == 'C' {
			paths = 2
		}
		if i+paths >= len(f) {
			return nil, nil, nil, fmt.Errorf("raw record %q is missing its path", f[i])
		}
		file := policyscript.File{Path: f[i+paths]}
		switch code {
		case 'A', 'C':
			file.Status = policyscript.StatusAdded
		case 'M', 'T':
			file.Status = policyscript.StatusModified
		case 'D':
			file.Status = policyscript.StatusDeleted
		case 'R':
			file.Status, file.OldPath = policyscript.StatusRenamed, f[i+1]
		default:
			return nil, nil, nil, fmt.Errorf("raw record %q: unknown status", f[i])
		}
		n := 1
		if code == 'T' {
			n = 2
		}
		blob := head[3]
		if code == 'D' || head[1] == "160000" {
			blob = ""
		}
		files = append(files, file)
		blobs = append(blobs, blob)
		patches = append(patches, n)
		i += 1 + paths
	}
	var rest []byte
	if i < len(f) {
		rest = append([]byte(strings.Join(f[i:], "\x00")), 0)
	}
	nums, err := gitcmd.ParseNumstatZ(rest)
	if err != nil {
		return nil, nil, nil, err
	}
	if len(nums) != len(files) {
		return nil, nil, nil, fmt.Errorf("%d raw records but %d numstat records", len(files), len(nums))
	}
	for j, n := range nums {
		if n.Path != files[j].Path {
			return nil, nil, nil, fmt.Errorf("numstat record %d is %q, raw record is %q", j, n.Path, files[j].Path)
		}
		files[j].Added, files[j].Removed, files[j].Binary = n.Added, n.Removed, n.Binary
	}
	return files, blobs, patches, nil
}

// blobSizes reads the size of each blob in ids ("" skipped) with one
// cat-file --batch-check. A blob the repository lacks reads as size 0.
func blobSizes(ctx context.Context, gitDir string, ids []string) (map[string]int64, error) {
	sizes := map[string]int64{}
	var in bytes.Buffer
	for _, id := range ids {
		if _, seen := sizes[id]; id == "" || seen {
			continue
		}
		sizes[id] = 0
		in.WriteString(id + "\n")
	}
	if in.Len() == 0 {
		return sizes, nil
	}
	out, err := output(ctx, gitDir, &in, "cat-file", "--batch-check")
	if err != nil {
		return nil, fmt.Errorf("policy facts: blob sizes: %w", err)
	}
	for _, line := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		// "<id> <type> <size>", or "<id> missing".
		fields := strings.Fields(line)
		if len(fields) != 3 {
			continue
		}
		n, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("policy facts: blob size %q: %w", line, err)
		}
		sizes[fields[0]] = n
	}
	return sizes, nil
}

// diffs reads the added and removed lines of base..tip for files (files of
// the same range, so in the same order as the patch, with patches[i]
// patches for files[i]), keyed by each file's Path. It stops reading once the lines would pass
// policyscript.MaxDiffBytes and reports overCap with no diffs. A file with
// no lines (a binary file, a pure rename) has no entry.
func diffs(ctx context.Context, gitDir, base, tip string, files []policyscript.File, patches []int) (_ map[string]policyscript.Diff, overCap bool, err error) {
	if len(files) == 0 {
		return nil, false, nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	args := append([]string{"diff"}, diffFlags...)
	args = append(args, "-U0", "--end-of-options", base, tip, "--")
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: gitDir}, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, false, fmt.Errorf("policy facts: diff %s..%s: %w", base, tip, err)
	}
	if err := cmd.Start(); err != nil {
		return nil, false, fmt.Errorf("policy facts: diff %s..%s: %w", base, tip, err)
	}
	out, overCap, perr := parsePatch(bufio.NewReaderSize(stdout, 64<<10), files, patches)
	if overCap || perr != nil {
		cancel() // stop git; what it would still print is not wanted
		_ = cmd.Wait()
		if perr != nil {
			return nil, false, fmt.Errorf("policy facts: diff %s..%s: %w", base, tip, perr)
		}
		return nil, true, nil
	}
	if err := cmd.Wait(); err != nil {
		return nil, false, fmt.Errorf("policy facts: diff %s..%s: %w: %s", base, tip, err, strings.TrimSpace(stderr.String()))
	}
	return out, false, nil
}

// parsePatch parses `git diff -U0` output for files, which list the
// patch's files in order, files[i] printed as patches[i] patches (a
// typechange's deletion and creation join into one Diff). Each patch
// starts with a "diff --git" line; its
// hunks start with "@@ -a,b +c,d @@", after which exactly b removed and d
// added lines follow, so a removed line that reads "--- x" is never taken
// for a header. A "\ No newline at end of file" marker is skipped.
func parsePatch(r *bufio.Reader, files []policyscript.File, patches []int) (_ map[string]policyscript.Diff, overCap bool, err error) {
	out := map[string]policyscript.Diff{}
	idx := -1
	left := 0 // patches of files[idx] still to come
	var d policyscript.Diff
	flush := func() {
		if idx >= 0 && (len(d.Added) > 0 || len(d.Removed) > 0) {
			out[files[idx].Path] = d
		}
		d = policyscript.Diff{}
	}
	used := 0
	removed, added := 0, 0 // lines left in the current hunk
	for {
		line, tooLong, err := readLine(r, policyscript.MaxDiffBytes+1)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, false, err
		}
		if tooLong {
			return nil, true, nil
		}
		switch {
		case len(line) > 0 && line[0] == '\\':
			continue
		case removed > 0 || added > 0:
			switch {
			case len(line) > 0 && line[0] == '-' && removed > 0:
				removed--
				d.Removed = append(d.Removed, string(line[1:]))
			case len(line) > 0 && line[0] == '+' && added > 0:
				added--
				d.Added = append(d.Added, string(line[1:]))
			default:
				return nil, false, fmt.Errorf("unexpected line in hunk of %s: %q", files[idx].Path, clip(line))
			}
			if used += len(line); used > policyscript.MaxDiffBytes { // the line, less its sign, plus a separator
				return nil, true, nil
			}
		case bytes.HasPrefix(line, []byte("diff --git ")):
			if left > 0 {
				left--
				continue
			}
			flush()
			if idx++; idx >= len(files) {
				return nil, false, fmt.Errorf("patch has more files than the %d listed", len(files))
			}
			left = patches[idx] - 1
		case bytes.HasPrefix(line, []byte("@@ ")):
			if idx < 0 {
				return nil, false, fmt.Errorf("hunk before any file: %q", clip(line))
			}
			if removed, added, err = hunkCounts(line); err != nil {
				return nil, false, err
			}
		}
		// Anything else is a file header line (index, mode, rename, ---,
		// +++, Binary files ... differ).
	}
	if removed > 0 || added > 0 {
		return nil, false, errors.New("patch ends inside a hunk")
	}
	flush()
	if idx+1 != len(files) || left > 0 {
		return nil, false, fmt.Errorf("patch has %d files, %d listed", idx+1, len(files))
	}
	if len(out) == 0 {
		return nil, false, nil
	}
	return out, false, nil
}

// readLine reads one line without its "\n". A line longer than limit is
// skipped through to its end and reported as tooLong.
func readLine(r *bufio.Reader, limit int) (line []byte, tooLong bool, err error) {
	for {
		chunk, err := r.ReadSlice('\n')
		if len(line)+len(chunk) > limit+1 {
			tooLong = true
		} else {
			line = append(line, chunk...)
		}
		switch {
		case err == nil:
			return bytes.TrimSuffix(line, []byte("\n")), tooLong, nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case err == io.EOF && (len(line) > 0 || tooLong):
			return line, tooLong, nil // a last line with no "\n"
		default:
			return nil, false, err
		}
	}
}

// hunkCounts reads the old and new line counts of a hunk header,
// "@@ -l[,s] +l[,s] @@"; a count left out is 1.
func hunkCounts(line []byte) (removed, added int, err error) {
	fields := strings.Fields(string(line))
	if len(fields) < 4 || fields[3] != "@@" || !strings.HasPrefix(fields[1], "-") || !strings.HasPrefix(fields[2], "+") {
		return 0, 0, fmt.Errorf("hunk header %q", clip(line))
	}
	count := func(s string) (int, error) {
		_, n, ok := strings.Cut(s[1:], ",")
		if !ok {
			return 1, nil
		}
		return strconv.Atoi(n)
	}
	if removed, err = count(fields[1]); err != nil {
		return 0, 0, fmt.Errorf("hunk header %q: %w", clip(line), err)
	}
	if added, err = count(fields[2]); err != nil {
		return 0, 0, fmt.Errorf("hunk header %q: %w", clip(line), err)
	}
	return removed, added, nil
}

func clip(b []byte) string {
	if len(b) > 80 {
		return string(b[:80]) + "..."
	}
	return string(b)
}

// commitFormat prints, per commit, its id, author email, subject, raw
// message and trailers (unfolded, "key: value" a line), each ending in a
// NUL; -z ends each commit with one more.
const commitFormat = "--format=%H%x00%ae%x00%s%x00%B%x00%(trailers:only,unfold)"

// commits lists the commits of base..tip, oldest first.
func commits(ctx context.Context, gitDir, base, tip string) ([]policyscript.Commit, error) {
	out, err := output(ctx, gitDir, nil, "log", "--no-color", "--topo-order", "--reverse", "-z", commitFormat,
		"--end-of-options", tip, "^"+base, "--")
	if err != nil {
		return nil, fmt.Errorf("policy facts: commits %s..%s: %w", base, tip, err)
	}
	f := gitcmd.SplitZ(out)
	if len(f)%5 != 0 {
		return nil, fmt.Errorf("policy facts: commits %s..%s: %d fields is not 5 a commit", base, tip, len(f))
	}
	var cs []policyscript.Commit
	for i := 0; i < len(f); i += 5 {
		cs = append(cs, policyscript.Commit{
			SHA:         f[i],
			AuthorEmail: f[i+1],
			Subject:     f[i+2],
			Message:     strings.TrimRight(f[i+3], "\n"),
			Trailers:    parseTrailers(f[i+4]),
		})
	}
	return cs, nil
}

// parseTrailers reads %(trailers:only,unfold): one "key: value" a line.
// Keys stay as written; a key's values keep their order. nil for none.
func parseTrailers(s string) map[string][]string {
	var out map[string][]string
	for _, line := range strings.Split(s, "\n") {
		key, val, ok := strings.Cut(line, ":")
		key = strings.TrimSpace(key)
		if !ok || key == "" {
			continue
		}
		if out == nil {
			out = map[string][]string{}
		}
		out[key] = append(out[key], strings.TrimSpace(val))
	}
	return out
}

func output(ctx context.Context, gitDir string, stdin io.Reader, args ...string) ([]byte, error) {
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: gitDir}, args...)
	cmd.Stdin = stdin
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
