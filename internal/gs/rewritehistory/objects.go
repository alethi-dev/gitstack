package rewritehistory

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha1" //nolint:gosec // git's object ids are SHA-1
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"os/exec"
	"strings"
)

// treeEntry is one line of a git tree.
type treeEntry struct{ mode, name, id string }

const (
	modeFolder    = "40000"
	modeSubmodule = "160000"
)

func parseTree(body []byte) []treeEntry {
	var out []treeEntry
	for len(body) > 0 {
		head, rest, ok := bytes.Cut(body, []byte{0})
		if !ok || len(rest) < sha1.Size {
			break
		}
		mode, name, _ := strings.Cut(string(head), " ")
		out = append(out, treeEntry{mode, name, hex.EncodeToString(rest[:sha1.Size])})
		body = rest[sha1.Size:]
	}
	return out
}

func formatTree(entries []treeEntry) ([]byte, error) {
	var out []byte
	for _, e := range entries {
		out = append(append(append(append(out, e.mode...), ' '), e.name...), 0)
		id, err := hex.DecodeString(e.id)
		if err != nil {
			return nil, err
		}
		out = append(out, id...)
	}
	return out, nil
}

// header is one header of a commit or tag. The value has its further lines
// as they are, each after a newline and a space.
type header struct{ key, value string }

// parseHeaders splits a commit or tag into its headers and its message.
func parseHeaders(body []byte) (heads []header, message []byte) {
	head, message, _ := bytes.Cut(body, []byte("\n\n"))
	for line := range strings.Lines(strings.TrimSuffix(string(head), "\n")) {
		line = strings.TrimSuffix(line, "\n")
		if strings.HasPrefix(line, " ") && len(heads) > 0 {
			heads[len(heads)-1].value += "\n" + line
			continue
		}
		key, value, _ := strings.Cut(line, " ")
		heads = append(heads, header{key, value})
	}
	return heads, message
}

func formatHeaders(heads []header, message []byte) []byte {
	var out bytes.Buffer
	for _, h := range heads {
		out.WriteString(h.key + " " + h.value + "\n")
	}
	out.WriteByte('\n')
	out.Write(message)
	return out.Bytes()
}

// cutPerson splits an author, committer or tagger into "Name <email>" and
// the date after it.
func cutPerson(value string) (who, when string) {
	i := strings.LastIndexByte(value, '>') + 1
	return value[:i], value[i:]
}

// objectReader reads objects of a repo one at a time.
type objectReader struct {
	cmd *exec.Cmd
	in  io.WriteCloser
	out *bufio.Reader
}

func newObjectReader(ctx context.Context, dir string) (*objectReader, error) {
	cmd := exec.CommandContext(ctx, "git", "--no-replace-objects", "cat-file", "--batch")
	cmd.Dir, cmd.Stderr = dir, os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, gitErr("cat-file", err)
	}
	return &objectReader{cmd: cmd, in: in, out: bufio.NewReaderSize(out, 1<<16)}, nil
}

func (r *objectReader) read(id, want string) ([]byte, error) {
	if _, err := io.WriteString(r.in, id+"\n"); err != nil {
		return nil, gitErr("cat-file", err)
	}
	_, kind, body, err := readObject(r.out, nil)
	if err == nil && kind != want {
		err = fmt.Errorf("git cat-file: %s is a %s, not a %s", id, kind, want)
	}
	return body, err
}

func (r *objectReader) close() {
	_ = r.in.Close()
	_ = r.cmd.Wait()
}

var packKinds = map[string]byte{"commit": 1, "tree": 2, "blob": 3, "tag": 4}

// packWriter collects new objects in a pack beside the repo's own. Nothing
// is in the repo until store.
type packWriter struct {
	file *os.File
	out  *bufio.Writer
	z    *zlib.Writer
	has  map[string]bool
}

func newPackWriter(dir string) (*packWriter, error) {
	f, err := os.CreateTemp(dir, "rewritten-*.pack")
	if err != nil {
		return nil, err
	}
	p := &packWriter{file: f, out: bufio.NewWriterSize(f, 1<<20), has: map[string]bool{}}
	p.z = zlib.NewWriter(p.out)
	_, err = p.out.Write(make([]byte, 12)) // the header, written by store
	return p, err
}

func (p *packWriter) add(kind string, body []byte) (string, error) {
	h := sha1.New() //nolint:gosec // git's object ids are SHA-1
	fmt.Fprintf(h, "%s %d\x00", kind, len(body))
	h.Write(body)
	id := hex.EncodeToString(h.Sum(nil))
	if p.has[id] {
		return id, nil
	}
	p.has[id] = true
	size := uint64(len(body))
	b := packKinds[kind]<<4 | byte(size&15)
	for size >>= 4; size > 0; size >>= 7 {
		if err := p.out.WriteByte(b | 0x80); err != nil {
			return "", err
		}
		b = byte(size & 0x7f)
	}
	if err := p.out.WriteByte(b); err != nil {
		return "", err
	}
	p.z.Reset(p.out)
	if _, err := p.z.Write(body); err != nil {
		return "", err
	}
	return id, p.z.Close()
}

// store puts the pack into the repo at dir.
func (p *packWriter) store(ctx context.Context, dir string) error {
	if len(p.has) == 0 {
		return nil
	}
	if err := p.out.Flush(); err != nil {
		return err
	}
	head := binary.BigEndian.AppendUint32([]byte("PACK\x00\x00\x00\x02"), uint32(len(p.has))) //nolint:gosec // a pack cannot hold more
	if _, err := p.file.WriteAt(head, 0); err != nil {
		return err
	}
	if err := appendSum(p.file, sha1.New()); err != nil { //nolint:gosec // a pack ends in its SHA-1
		return err
	}
	if _, err := p.file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return runTo(ctx, dir, p.file, io.Discard, os.Stderr, "index-pack", "--stdin")
}

func appendSum(f *os.File, h hash.Hash) error {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	_, err := f.Write(h.Sum(nil))
	return err
}

func (p *packWriter) close() error {
	return errors.Join(p.file.Close(), os.Remove(p.file.Name()))
}
