// Package objstore stores immutable files: the bucket of
// docs/design/2026-10-17-cloud-storage.md. Repo pack files live here, named
// by their checksum and never overwritten.
//
// The interface is the subset of S3 (and Cloudflare R2) the storage core
// needs, so an S3 implementation is a thin client: Put is a PutObject with
// If-None-Match: * and x-amz-checksum-sha256, Get and GetRange are
// GetObject with and without a Range header, List is ListObjectsV2 over a
// prefix, Delete is DeleteObject. S3 is that client; Dir is the
// folder-backed implementation for the sandbox and tests; Faulty wraps any
// Store to inject faults. Open picks one from a GITSTACK_OBJSTORE value.
// Every backend passes the same contract tests (contract_test.go).
package objstore

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// Store holds immutable files under slash-separated keys.
type Store interface {
	// Put stores size bytes from body under key. The bytes must hash to
	// sum (SHA-256), or Put fails with ErrChecksum and stores nothing. A
	// key is written once: Put never replaces a stored file, and fails
	// with ErrExists when the key holds other bytes. A key that already
	// holds exactly these bytes is success, since on a bucket that is
	// what a put meets when its own bytes landed and the answer did not.
	// A Put that returns an error may or may not have stored the file
	// (the connection can drop after the store took it); callers that
	// retry use a fresh key.
	Put(ctx context.Context, key string, body io.Reader, size int64, sum Sum) error
	// Get opens the file under key. It fails with ErrNotFound when there
	// is none.
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	// GetRange opens n bytes of the file under key, starting at offset.
	GetRange(ctx context.Context, key string, offset, n int64) (io.ReadCloser, error)
	// List calls fn for every file whose key starts with prefix, in key
	// order. An error from fn stops the listing and is returned.
	List(ctx context.Context, prefix string, fn func(Object) error) error
	// First returns the first file, in key order, whose key starts with
	// prefix, and false when there is none: a probe for one key, never a
	// listing (S3: one ListObjectsV2 with max-keys=1).
	First(ctx context.Context, prefix string) (Object, bool, error)
	// Delete removes the file under key. Deleting a missing key succeeds,
	// as it does on S3.
	Delete(ctx context.Context, key string) error
}

// Object is one listed file.
type Object struct {
	Key      string
	Size     int64
	Modified time.Time
}

// Sum is a SHA-256 checksum.
type Sum [sha256.Size]byte

// SumOf returns the checksum of b.
func SumOf(b []byte) Sum { return sha256.Sum256(b) }

func (s Sum) String() string { return fmt.Sprintf("%x", s[:]) }

var (
	// ErrNotFound is returned for a key that is not stored.
	ErrNotFound = errors.New("objstore: not found")
	// ErrExists is returned by Put for a key that holds other bytes.
	ErrExists = errors.New("objstore: key already stored")
	// ErrChecksum is returned by Put when the bytes do not match the
	// checksum or the size given.
	ErrChecksum = errors.New("objstore: checksum mismatch")
)

// ValidKey reports whether key is a well-formed object key: non-empty
// slash-separated segments with no "." or ".." segment, no leading or
// trailing slash, and none of the characters S3 treats specially.
func ValidKey(key string) error {
	if key == "" || strings.HasPrefix(key, "/") || strings.HasSuffix(key, "/") {
		return fmt.Errorf("objstore: bad key %q", key)
	}
	for _, seg := range strings.Split(key, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("objstore: bad key %q", key)
		}
	}
	for _, r := range key {
		if r < 0x20 || r == 0x7f || r == '\\' {
			return fmt.Errorf("objstore: bad key %q", key)
		}
	}
	return nil
}
