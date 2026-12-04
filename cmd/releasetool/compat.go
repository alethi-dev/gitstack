package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
)

// Compat is a release's compat.json asset. GoReleaser lists it in the
// checksums file, so the minisign signature over the checksums covers it:
// gs update and the server's update check read the floors from it, and a
// self-hoster can pin the image by the digest it names.
type Compat struct {
	Version   string `json:"version"`
	MinServer string `json:"min_server"`
	MinClient string `json:"min_client"`
	// ImageDigest is the server image's digest, sha256:<hex>. Empty until
	// releases publish an image.
	ImageDigest string `json:"image_digest,omitempty"`
}

var imageDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// NewCompat is the compat.json for releasing version from src. It refuses
// a version the source does not name, as Check does, so the asset never
// carries floors from another release line.
func NewCompat(version string, src Source, digest string) (Compat, error) {
	if !plainVersion.MatchString(version) {
		return Compat{}, fmt.Errorf("%q is not a plain X.Y.Z version", version)
	}
	if version != src.Release {
		return Compat{}, fmt.Errorf("the source says Release = %q in internal/buildinfo/release.go, not %q", src.Release, version)
	}
	if digest != "" && !imageDigest.MatchString(digest) {
		return Compat{}, fmt.Errorf("image digest %q is not sha256:<64 hex digits>", digest)
	}
	return Compat{Version: version, MinServer: src.MinServer, MinClient: src.MinClient, ImageDigest: digest}, nil
}

func runCompat(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("compat", flag.ContinueOnError)
	fs.SetOutput(stderr)
	version := fs.String("version", "", "the version being released, without the v prefix")
	digest := fs.String("image-digest", "", "the server image's digest, sha256:<hex>, when the release publishes one")
	out := fs.String("out", "", "the file to write")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *out == "" {
		fmt.Fprintln(stderr, "compat: -out is required")
		return 2
	}
	c, err := NewCompat(*version, source, *digest)
	if err != nil {
		fmt.Fprintf(stderr, "refusing to write compat.json for %s: %v\n", *version, err)
		return 1
	}
	body, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		fmt.Fprintf(stderr, "compat: %v\n", err)
		return 1
	}
	if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
		fmt.Fprintf(stderr, "compat: %v\n", err)
		return 1
	}
	if err := os.WriteFile(*out, append(body, '\n'), 0o644); err != nil {
		fmt.Fprintf(stderr, "compat: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "wrote %s: %s\n", *out, body)
	return 0
}
