package rewritehistory

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// ReadPatterns reads what to search for: one text per line, or the file
// given to git filter-repo --replace-text, whose replacements ("==>...")
// are left out. A line may start with literal: or regex:.
func ReadPatterns(r io.Reader) ([]*regexp.Regexp, error) {
	var out []*regexp.Regexp
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 16<<20)
	for n := 1; sc.Scan(); n++ {
		line, _, _ := strings.Cut(strings.TrimSuffix(sc.Text(), "\r"), "==>")
		expr := ""
		switch kind, rest, _ := strings.Cut(line, ":"); kind {
		case "regex":
			expr = rest
		case "glob":
			return nil, fmt.Errorf("line %d: glob: patterns cannot be searched for; write it as regex: or as plain text", n)
		case "literal":
			expr = regexp.QuoteMeta(rest)
		default:
			expr = regexp.QuoteMeta(line)
		}
		if expr == "" {
			continue
		}
		re, err := regexp.Compile("(?m)" + expr)
		if err != nil {
			// The error would print the text.
			return nil, fmt.Errorf("line %d is not a regular expression gs can read", n)
		}
		out = append(out, re)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("the file has no text to search for")
	}
	return out, nil
}

// Hit is one object of the rewritten history that still has a text. Line is
// the pattern's place in the file: the text itself is never printed.
type Hit struct {
	Kind    string `json:"kind"` // file, folder, commit or tag
	ID      string `json:"id"`
	Path    string `json:"path,omitempty"`
	Pattern int    `json:"pattern"`
}

// Check searches every file, name and message of the clone's rewritten
// history, and returns what it found and how many objects it read.
func Check(ctx context.Context, dir string, patterns []*regexp.Regexp) (hits []Hit, read int, err error) {
	if _, err := Load(dir); err != nil {
		return nil, 0, err
	}
	refs, err := history(ctx, dir)
	if err != nil {
		return nil, 0, err
	}
	var list bytes.Buffer
	if err := runTo(ctx, dir, names(refs), &list, os.Stderr, "rev-list", "--objects", "--stdin"); err != nil {
		return nil, 0, err
	}
	paths := map[string]string{}
	var ids strings.Builder
	for line := range strings.Lines(list.String()) {
		id, path, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		paths[id] = path
		ids.WriteString(id + "\n")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "--no-replace-objects", "cat-file", "--batch", "--buffer")
	cmd.Dir, cmd.Stdin, cmd.Stderr = filepath.Clean(dir), strings.NewReader(ids.String()), os.Stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, 0, err
	}
	if err := cmd.Start(); err != nil {
		return nil, 0, gitErr("cat-file", err)
	}
	in := bufio.NewReaderSize(pipe, 1<<20)
	for range paths {
		head, err := in.ReadString('\n')
		if err != nil {
			return nil, read, gitErr("cat-file", err)
		}
		f := strings.Fields(head)
		if len(f) != 3 {
			return nil, read, fmt.Errorf("git cat-file: %s", strings.TrimSpace(head))
		}
		size, err := strconv.Atoi(f[2])
		if err != nil {
			return nil, read, gitErr("cat-file", err)
		}
		body := make([]byte, size+1)
		if _, err := io.ReadFull(in, body); err != nil {
			return nil, read, gitErr("cat-file", err)
		}
		read++
		kind := map[string]string{"blob": "file", "tree": "folder"}[f[1]]
		if kind == "" {
			kind = f[1]
		}
		for i, re := range patterns {
			if re.Match(body[:size]) {
				hits = append(hits, Hit{Kind: kind, ID: f[0], Path: paths[f[0]], Pattern: i + 1})
			}
		}
	}
	return hits, read, gitDone("cat-file", cmd.Wait())
}

func gitDone(verb string, err error) error {
	if err == nil {
		return nil
	}
	return gitErr(verb, err)
}
