package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// composeImage is the default image in the shipped compose.yaml. The
// release's copy names the release's own image tag in its place, so a
// downloaded compose.yaml runs the version it came with until GITSTACK_IMAGE
// says otherwise.
const composeImage = "${GITSTACK_IMAGE:-ghcr.io/alethi-dev/gitstack:latest}"

// PinCompose is the shipped compose.yaml, body, with its default image
// pinned to version. It refuses a version the source does not name, as
// NewCompat does, and a file that does not name the default image exactly
// once.
func PinCompose(body []byte, version string, src Source) ([]byte, error) {
	if !plainVersion.MatchString(version) {
		return nil, fmt.Errorf("%q is not a plain X.Y.Z version", version)
	}
	if version != src.Release {
		return nil, fmt.Errorf("the source says Release = %q in internal/buildinfo/release.go, not %q", src.Release, version)
	}
	if n := bytes.Count(body, []byte(composeImage)); n != 1 {
		return nil, fmt.Errorf("compose.yaml names the image %d times, not once as %s", n, composeImage)
	}
	pinned := "${GITSTACK_IMAGE:-ghcr.io/alethi-dev/gitstack:" + version + "}"
	return bytes.Replace(body, []byte(composeImage), []byte(pinned), 1), nil
}

func runCompose(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("compose", flag.ContinueOnError)
	fs.SetOutput(stderr)
	version := fs.String("version", "", "the version being released, without the v prefix")
	in := fs.String("in", "compose.yaml", "the shipped compose file")
	out := fs.String("out", "", "the file to write")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *out == "" {
		fmt.Fprintln(stderr, "compose: -out is required")
		return 2
	}
	body, err := os.ReadFile(*in)
	if err != nil {
		fmt.Fprintf(stderr, "compose: %v\n", err)
		return 1
	}
	pinned, err := PinCompose(body, *version, source)
	if err != nil {
		fmt.Fprintf(stderr, "refusing to write compose.yaml for %s: %v\n", *version, err)
		return 1
	}
	if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
		fmt.Fprintf(stderr, "compose: %v\n", err)
		return 1
	}
	if err := os.WriteFile(*out, pinned, 0o644); err != nil {
		fmt.Fprintf(stderr, "compose: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "wrote %s with image ghcr.io/alethi-dev/gitstack:%s\n", *out, *version)
	return 0
}
