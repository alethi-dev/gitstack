package store

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// The git plumbing the store still runs on a repo's own refs: the patchset
// pins and manifests, which stay in git, and the audit's view of every ref.

// CheckOpAuthor reports whether reviewID and authorULID name an op log
// someone can write: a review id and a ULID.
func CheckOpAuthor(reviewID, authorULID string) error {
	if !reviewid.Valid(reviewID) {
		return fmt.Errorf("invalid review id %q", reviewID)
	}
	if !ulid.Valid(authorULID) {
		return fmt.Errorf("invalid user_ulid %q", authorULID)
	}
	return nil
}

// forEachBlob streams the bodies of shas through a single `git cat-file
// --batch` subprocess, invoking fn once per SHA in input order. A SHA the
// object store no longer has yields fn(i, nil); a SHA naming a non-blob
// object aborts with an error. fn's body slice is owned by the callee. A
// non-nil error from fn aborts the walk.
func forEachBlob(ctx context.Context, bare string, shas []string, fn func(i int, body []byte) error) error {
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "cat-file", "--batch")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("cat-file --batch stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("cat-file --batch stdout: %w", err)
	}
	var errb bytes.Buffer
	cmd.Stderr = &errb
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("cat-file --batch: %w", err)
	}
	// Feed requests from a goroutine so a full stdin pipe can never deadlock
	// against the un-drained stdout pipe.
	go func() {
		defer stdin.Close()
		w := bufio.NewWriter(stdin)
		for _, sha := range shas {
			if _, err := w.WriteString(sha + "\n"); err != nil {
				return
			}
		}
		_ = w.Flush()
	}()
	br := bufio.NewReader(stdout)
	abort := func(err error) error {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return err
	}
	for i := range shas {
		header, err := br.ReadString('\n')
		if err != nil {
			return abort(fmt.Errorf("cat-file --batch read header: %w\n%s", err, errb.String()))
		}
		fields := strings.Fields(strings.TrimSpace(header))
		if len(fields) == 2 && fields[1] == "missing" {
			if err := fn(i, nil); err != nil {
				return abort(err)
			}
			continue
		}
		if len(fields) != 3 {
			return abort(fmt.Errorf("cat-file --batch: unexpected header %q", strings.TrimSpace(header)))
		}
		if fields[1] != "blob" {
			// A meta ref pointing at a commit/tree is repo corruption; name it
			// instead of letting the JSON decode produce a misleading error.
			return abort(fmt.Errorf("cat-file --batch: object %s is a %s, expected blob", fields[0], fields[1]))
		}
		size, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil || size < 0 {
			return abort(fmt.Errorf("cat-file --batch: bad size in header %q", strings.TrimSpace(header)))
		}
		body := make([]byte, size)
		if _, err := io.ReadFull(br, body); err != nil {
			return abort(fmt.Errorf("cat-file --batch read body %s: %w", fields[0], err))
		}
		if _, err := br.Discard(1); err != nil { // trailing LF after each body
			return abort(fmt.Errorf("cat-file --batch trailer: %w", err))
		}
		if err := fn(i, body); err != nil {
			return abort(err)
		}
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("cat-file --batch: %w\n%s", err, errb.String())
	}
	return nil
}

func catBlob(ctx context.Context, bare, sha string) ([]byte, error) {
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "cat-file", "-p", sha)
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("cat-file %s: %w\n%s", sha, err, errb.String())
	}
	return out.Bytes(), nil
}

// listRefs returns every ref under prefix; an empty prefix lists them all.
func listRefs(ctx context.Context, bare, prefix string) ([]string, error) {
	args := []string{"for-each-ref", "--format=%(refname)"}
	if prefix != "" {
		args = append(args, prefix)
	}
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, args...)
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("for-each-ref %s: %w\n%s", prefix, err, errb.String())
	}
	var refs []string
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if line == "" {
			continue
		}
		refs = append(refs, line)
	}
	return refs, nil
}

func deleteRef(ctx context.Context, bare, ref string) error {
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "update-ref", "-d", ref)
	var errb bytes.Buffer
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		s := errb.String()
		// update-ref -d returns 0 even if the ref didn't exist in modern git;
		// older git emits "ref ... does not exist" — treat as success.
		if strings.Contains(s, "does not exist") {
			return nil
		}
		return fmt.Errorf("update-ref -d %s: %w\n%s", ref, err, s)
	}
	return nil
}
