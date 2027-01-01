package rewritehistory

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Text is one line of a text file: what to look for, and what goes there
// instead.
type Text struct {
	// Line is its place in the file. Messages name that, never the text.
	Line int
	re   *regexp.Regexp
	with []byte
}

// removedMark is what stands where a text was, unless its line says.
const removedMark = "***REMOVED***"

// ReadTexts reads one text per line, or the file given to git filter-repo
// --replace-text. A line may start with literal: or regex:, and may end
// with ==> and a replacement.
func ReadTexts(r io.Reader) ([]Text, error) {
	var out []Text
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 16<<20)
	for n := 1; sc.Scan(); n++ {
		line, with, has := strings.Cut(strings.TrimSuffix(sc.Text(), "\r"), "==>")
		if !has {
			with = removedMark
		}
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
			if has {
				return nil, fmt.Errorf("line %d has a replacement and no text to replace", n)
			}
			continue
		}
		re, err := regexp.Compile("(?m)" + expr)
		if err != nil {
			// The error would print the text.
			return nil, fmt.Errorf("line %d is not a regular expression gs can read", n)
		}
		if re.MatchString("") {
			return nil, fmt.Errorf("line %d matches where there is no text at all, so it would match everywhere", n)
		}
		out = append(out, Text{Line: n, re: re, with: []byte(with)})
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
// the text's place in its file: the text itself is never printed.
type Hit struct {
	Kind string `json:"kind"` // file, folder, commit or tag
	ID   string `json:"id"`
	Path string `json:"path,omitempty"`
	Line int    `json:"line"`
}

// Check searches every file, name and message of the clone's rewritten
// history, and returns what it found and how many objects it read.
func Check(ctx context.Context, dir string, texts []Text) (hits []Hit, read int, err error) {
	if _, err := Load(dir); err != nil {
		return nil, 0, err
	}
	refs, err := history(ctx, dir)
	if err != nil {
		return nil, 0, err
	}
	ids, paths, err := reachable(ctx, dir, refs)
	if err != nil {
		return nil, 0, err
	}
	err = eachObject(ctx, dir, ids, func(id, kind string, body []byte) error {
		read++
		parts := searched(kind, body)
		if kind == "blob" {
			parts = append(parts, wide(body)...)
		}
		if name := map[string]string{"blob": "file", "tree": "folder"}[kind]; name != "" {
			kind = name
		}
		for _, text := range texts {
			for _, part := range parts {
				if text.re.Match(part) {
					hits = append(hits, Hit{Kind: kind, ID: id, Path: paths[id], Line: text.Line})
					break
				}
			}
		}
		return nil
	})
	return hits, read, err
}

// notText reports whether git takes body for a file that is not text.
func notText(body []byte) bool {
	return bytes.IndexByte(body[:min(len(body), 8000)], 0) >= 0
}

// wide is body read as UTF-16, both ways round, when it could be: some
// Windows programs save text that way, and git takes it for binary.
func wide(body []byte) [][]byte {
	marked := bytes.HasPrefix(body, []byte("\xff\xfe")) || bytes.HasPrefix(body, []byte("\xfe\xff"))
	if !marked && !notText(body) {
		return nil
	}
	var out [][]byte
	for _, order := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
		text := make([]byte, 0, len(body)/2)
		for i := 0; i+1 < len(body); i += 2 {
			r := rune(order.Uint16(body[i:]))
			if utf16.IsSurrogate(r) && i+3 < len(body) {
				if both := utf16.DecodeRune(r, rune(order.Uint16(body[i+2:]))); both != utf8.RuneError {
					r = both
					i += 2
				}
			}
			text = utf8.AppendRune(text, r)
		}
		out = append(out, text)
	}
	return out
}

// searched is what a person wrote in an object: the ids and dates git keeps
// beside it are left out, since a short text can be in one by chance.
func searched(kind string, body []byte) [][]byte {
	switch kind {
	case "tree":
		var names [][]byte
		for _, e := range parseTree(body) {
			names = append(names, []byte(e.name))
		}
		return names
	case "commit", "tag":
		heads, message := parseHeaders(body)
		parts := [][]byte{message}
		for _, h := range heads {
			switch h.key {
			case "tree", "parent", "object", "type", "tag", "encoding":
			case "author", "committer", "tagger":
				who, _ := cutPerson(h.value)
				parts = append(parts, []byte(who))
			default:
				parts = append(parts, []byte(h.value))
			}
		}
		return parts
	}
	return [][]byte{body}
}

// reachable is every object refs reach, commits first, and a path for each
// file and folder.
func reachable(ctx context.Context, dir string, refs map[string]string) (ids []string, paths map[string]string, err error) {
	var list bytes.Buffer
	if err := runTo(ctx, dir, names(refs), &list, os.Stderr, "rev-list", "--objects", "--stdin"); err != nil {
		return nil, nil, err
	}
	paths = map[string]string{}
	for line := range strings.Lines(list.String()) {
		id, path, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		if _, ok := paths[id]; !ok {
			ids = append(ids, id)
		}
		paths[id] = path
	}
	return ids, paths, nil
}

// eachObject reads the objects of the repo at dir that ids name, in order.
// A body is only good until use returns.
func eachObject(ctx context.Context, dir string, ids []string, use func(id, kind string, body []byte) error) error {
	if len(ids) == 0 {
		return nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "--no-replace-objects", "cat-file", "--batch", "--buffer")
	cmd.Dir, cmd.Stdin, cmd.Stderr = dir, strings.NewReader(strings.Join(ids, "\n")+"\n"), os.Stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return gitErr("cat-file", err)
	}
	in := bufio.NewReaderSize(pipe, 1<<20)
	var buf []byte
	for range ids {
		id, kind, body, err := readObject(in, buf)
		if err == nil {
			err = use(id, kind, body)
		}
		if err != nil {
			cancel()
			_ = cmd.Wait()
			return err
		}
		buf = body[:0]
	}
	return gitDone("cat-file", cmd.Wait())
}

// readObject reads one answer of git cat-file --batch, into buf when it fits.
func readObject(in *bufio.Reader, buf []byte) (id, kind string, body []byte, err error) {
	head, err := in.ReadString('\n')
	if err != nil {
		return "", "", nil, gitErr("cat-file", err)
	}
	f := strings.Fields(head)
	if len(f) != 3 {
		return "", "", nil, fmt.Errorf("git cat-file: %s", strings.TrimSpace(head))
	}
	size, err := strconv.Atoi(f[2])
	if err != nil {
		return "", "", nil, gitErr("cat-file", err)
	}
	if cap(buf) < size+1 {
		buf = make([]byte, size+1)
	}
	buf = buf[:size+1]
	if _, err := io.ReadFull(in, buf); err != nil {
		return "", "", nil, gitErr("cat-file", err)
	}
	return f[0], f[1], buf[:size], nil
}

func gitDone(verb string, err error) error {
	if err == nil {
		return nil
	}
	return gitErr(verb, err)
}
