package selfupdate

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"path"
)

// maxBinary caps the gs binary taken from an archive.
const maxBinary = 100 << 20

// binaryName is the gs entry in a release archive (.goreleaser.yml puts
// it at the archive's root).
const binaryName = "gs"

// ExtractGS returns the gs binary from a release's .tar.gz archive, from
// bytes already checked against the signed checksums. The entry must be a
// regular file at the archive's root, at most 100 MiB, and there must be
// exactly one; everything else in the archive is ignored.
func ExtractGS(archive []byte) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, fmt.Errorf("release archive: %w", err)
	}
	tr := tar.NewReader(zr)
	var bin []byte
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("release archive: %w", err)
		}
		if path.Clean(h.Name) != binaryName {
			continue
		}
		if bin != nil {
			return nil, errors.New("release archive: more than one gs entry")
		}
		if h.Typeflag != tar.TypeReg {
			return nil, fmt.Errorf("release archive: the gs entry is not a regular file (type %q)", h.Typeflag)
		}
		if h.Size > maxBinary {
			return nil, fmt.Errorf("release archive: the gs entry is %d bytes, over %d", h.Size, maxBinary)
		}
		bin, err = io.ReadAll(io.LimitReader(tr, maxBinary+1))
		if err != nil {
			return nil, fmt.Errorf("release archive: %w", err)
		}
		if int64(len(bin)) != h.Size {
			return nil, errors.New("release archive: the gs entry is truncated")
		}
	}
	if bin == nil {
		return nil, errors.New("release archive: no gs entry")
	}
	return bin, nil
}
